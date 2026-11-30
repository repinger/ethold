package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func NewHTTPClient() (*http.Client, error) {
	return &http.Client{Timeout: 10 * time.Second}, nil
}

func waitPendingDeletions(tn *TelegramNotifier) {
	tn.deleteWg.Wait()
}

func TestTelegramNotifier_PollOnce(t *testing.T) {
	var offsetRequested atomic.Int64
	var sentMessages []string
	var sentMu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot12345/getUpdates":
			offsetStr := r.URL.Query().Get("offset")
			var off int64
			fmt.Sscanf(offsetStr, "%d", &off)
			offsetRequested.Store(off)

			resp := tgUpdatesResponse{
				Ok: true,
				Result: []tgUpdate{
					{
						UpdateID: 100,
						Message: &tgMessage{
							MessageID: 1,
							Chat:      tgChat{ID: 999888},
							Text:      "/ping",
						},
					},
					{
						UpdateID: 101,
						Message: &tgMessage{
							MessageID: 2,
							Chat:      tgChat{ID: 111222}, // unauthorized chat ID
							Text:      "/ping",
						},
					},
					{
						UpdateID: 102,
						Message: &tgMessage{
							MessageID: 3,
							Chat:      tgChat{ID: 999888},
							Text:      "/status@TestBot", // with bot suffix
						},
					},
				},
			}
			json.NewEncoder(w).Encode(resp)

		case "/bot12345/sendMessage":
			var payload tgSendMessagePayload
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sentMu.Lock()
			sentMessages = append(sentMessages, payload.Text)
			sentMu.Unlock()
			w.Write([]byte(`{"ok":true}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "12345", "999888")
	ctx := context.Background()

	var handledCmds []string
	handler := func(ctx context.Context, cmd string) string {
		handledCmds = append(handledCmds, cmd)
		if cmd == "/ping" {
			return "pong"
		}
		if cmd == "/status" {
			return "all good"
		}
		return "unknown"
	}

	nextOffset, err := tn.PollOnce(ctx, 50, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}

	if nextOffset != 103 {
		t.Errorf("expected nextOffset 103, got %d", nextOffset)
	}

	if offsetRequested.Load() != 50 {
		t.Errorf("expected offset 50 sent to server, got %d", offsetRequested.Load())
	}

	// Should only handle 2 authorized commands (/ping and /status), ignoring chat 111222
	if len(handledCmds) != 2 {
		t.Fatalf("expected 2 handled commands, got %d: %v", len(handledCmds), handledCmds)
	}
	if handledCmds[0] != "/ping" || handledCmds[1] != "/status" {
		t.Errorf("unexpected handled commands: %v", handledCmds)
	}

	sentMu.Lock()
	defer sentMu.Unlock()
	if len(sentMessages) != 2 {
		t.Fatalf("expected 2 sent messages, got %d: %v", len(sentMessages), sentMessages)
	}
	if sentMessages[0] != "pong" || sentMessages[1] != "all good" {
		t.Errorf("unexpected replies: %v", sentMessages)
	}
}

func TestTelegramNotifier_ParseCommand(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"/status", "/status"},
		{"/status@EtholBot", "/status"},
		{"/check now please", "/check"},
		{"/ping", "/ping"},
		{"/STATUS", "/status"},
		{"/Status", "/status"},
		{"/STATUS@EtholBot", "/status"},
		{"/Check", "/check"},
		{"/Jadwal", "/jadwal"},
		{"/HELP", "/help"},
		// Interactive emoji labels
		{"📅 Jadwal", "/jadwal"},
		{"📝 Tugas", "/tugas"},
		{"👥 Presensi Kelas", "/presensi_kelas"},
		{"👥 Peserta", "/peserta"},
		{"📊 Rekap", "/rekap"},
		{"⚡ Scan Presensi", "/check"},
		{"📌 Hari Ini", "/today"},
		{"📚 Materi", "/materi"},
		{"📢 Pengumuman", "/pengumuman"},
		{"ℹ️ Status", "/status"},
		{"❓ Bantuan", "/help"},
		{"🎓 Ujian", "/ujian"},
		{"📖 Mata Kuliah", "/courses"},
		{"👤 Profil", "/whoami"},
		{"🔄 Relogin", "/relogin"},
		{"⏸️ Pause", "/pause"},
		{"▶️ Resume", "/resume"},
		{"🛠️ Debug", "/debug"},
		{"🏓 Ping", "/ping"},
		// Plain text aliases
		{"jadwal", "/jadwal"},
		{"JADWAL", "/jadwal"},
		{"schedule", "/jadwal"},
		{"tugas", "/tugas"},
		{"peserta", "/peserta"},
		{"ujian", "/ujian"},
		{"matkul", "/courses"},
		{"courses", "/courses"},
		{"profil", "/whoami"},
		{"whoami", "/whoami"},
		{"relogin", "/relogin"},
		{"pause", "/pause"},
		{"jeda", "/pause"},
		{"resume", "/resume"},
		{"lanjut", "/resume"},
		{"debug", "/debug"},
		{"ping", "/ping"},
		{"bantuan", "/help"},
		{"help", "/help"},
		{"start", "/start"},
		// Negative / unknown
		{"/status\twith\ttabs", "/status"},
		{"/status\nwith\nnewlines", "/status"},
		{"/status\r\nwith\rcrlf", "/status"},
		{"/status@BotName with trailing args", "/status"},
		{"/", "/"},
		{"hello", ""},
		{"", ""},
		{"   ", ""},
		{"unknown text message", ""},
	}

	for _, tt := range tests {
		got := parseCommand(tt.input)
		if got != tt.expected {
			t.Errorf("parseCommand(%q) = %q, expected %q", tt.input, got, tt.expected)
		}
	}
}

func BenchmarkParseCommand(b *testing.B) {
	inputs := []string{
		"/jadwal",
		"/jadwal@EtholBot",
		"📅 Jadwal",
		"jadwal",
		"⚡ Scan Presensi",
		"unknown command text",
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		for _, input := range inputs {
			_ = parseCommand(input)
		}
	}
}

func TestTelegramNotifier_SendMessage_SplitLongMessage(t *testing.T) {
	var receivedRequests []string
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botsecrettoken123/sendMessage" {
			http.NotFound(w, r)
			return
		}
		var payload tgSendMessagePayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(payload.Text) > 4000 {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message is too long"}`))
			return
		}
		mu.Lock()
		receivedRequests = append(receivedRequests, payload.Text)
		mu.Unlock()
		w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "secrettoken123", "999888")

	// Generate a message of ~9000 characters with 100 lines
	var sb strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&sb, "%d. Line with some content describing student attendance roster %d\n", i, i)
	}
	longMsg := sb.String()
	if len(longMsg) < 6000 {
		t.Fatalf("expected longMsg > 6000 chars, got %d", len(longMsg))
	}

	err = tn.SendMessage(context.Background(), longMsg)
	if err != nil {
		t.Fatalf("expected SendMessage to succeed with splitting, got error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(receivedRequests) < 2 {
		t.Fatalf("expected message to be split into at least 2 requests, got %d", len(receivedRequests))
	}
	for i, chunk := range receivedRequests {
		if len(chunk) > 4000 {
			t.Errorf("chunk %d exceeded 4000 chars: %d", i, len(chunk))
		}
	}
}

func TestTelegramNotifier_SendMessage_ErrorBodyIncluded(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message is too long"}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "mytoken", "999888")
	err = tn.SendMessage(context.Background(), "hello")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "Bad Request: message is too long") {
		t.Errorf("expected error to include Telegram error description, got: %v", err)
	}
}

func TestTelegramNotifier_SanitizeError(t *testing.T) {
	token := "my-super-secret-token"
	tn := NewTelegramNotifier(nil, "", token, "123")

	baseErr := errors.New("underlying network issue")
	rawErr := fmt.Errorf("request to https://api.telegram.org/bot%s/getUpdates failed: %w", token, baseErr)
	sanitized := tn.sanitizeError(rawErr)
	if strings.Contains(sanitized.Error(), token) {
		t.Errorf("token leaked in sanitized error: %v", sanitized)
	}
	if !strings.Contains(sanitized.Error(), "[REDACTED]") {
		t.Errorf("expected [REDACTED] in sanitized error: %v", sanitized)
	}
	if !errors.Is(sanitized, baseErr) {
		t.Errorf("errors.Is broke across sanitizeError: expected baseErr, got %v", sanitized)
	}

	// Unchanged error should return unchanged
	plainErr := errors.New("plain error without token")
	if got := tn.sanitizeError(plainErr); !errors.Is(got, plainErr) {
		t.Errorf("expected plainErr returned when token not present")
	}
}

func TestTelegramNotifier_RateLimiter_SpamSuppression(t *testing.T) {
	var sentPayloads []tgSendMessagePayload
	var sentMu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123/getUpdates":
			var updates []tgUpdate
			for i := 1; i <= 10; i++ {
				updates = append(updates, tgUpdate{
					UpdateID: int64(100 + i),
					Message: &tgMessage{
						MessageID: int64(i),
						Chat:      tgChat{ID: 555},
						Text:      "/status",
					},
				})
			}
			json.NewEncoder(w).Encode(tgUpdatesResponse{Ok: true, Result: updates})
		case "/bot123/sendMessage":
			var p tgSendMessagePayload
			_ = json.NewDecoder(r.Body).Decode(&p)
			sentMu.Lock()
			sentPayloads = append(sentPayloads, p)
			sentMu.Unlock()
			w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "555")
	var handledCount int
	handler := func(ctx context.Context, cmd string) string {
		handledCount++
		return "status-ok"
	}

	nextOffset, err := tn.PollOnce(context.Background(), 1, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	if nextOffset != 111 {
		t.Errorf("expected nextOffset 111, got %d", nextOffset)
	}

	// Burst is 3, so only 3 commands should be executed
	if handledCount != 3 {
		t.Errorf("expected 3 handled commands, got %d", handledCount)
	}

	sentMu.Lock()
	defer sentMu.Unlock()
	// 3 replies + 1 rate-limit warning (subsequent rate-limited commands suppressed)
	if len(sentPayloads) != 4 {
		t.Fatalf("expected 4 sent messages (3 replies + 1 warning), got %d: %v", len(sentPayloads), sentPayloads)
	}
	for i := 0; i < 3; i++ {
		if sentPayloads[i].DisableNotification {
			t.Errorf("expected reply %d DisableNotification false, got true", i)
		}
	}
	if !sentPayloads[3].DisableNotification {
		t.Errorf("expected warning message DisableNotification true, got false")
	}
	if !strings.Contains(sentPayloads[3].Text, "Terlalu banyak perintah") {
		t.Errorf("expected warning message at index 3, got %q", sentPayloads[3].Text)
	}
}

func TestTelegramNotifier_SendMessage_Retry429(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		att := attempts.Add(1)
		if att == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "token", "chat1")
	err = tn.SendMessage(context.Background(), "test retry")
	if err != nil {
		t.Fatalf("expected SendMessage to succeed after retry, got %v", err)
	}
	if attempts.Load() != 2 {
		t.Errorf("expected 2 attempts, got %d", attempts.Load())
	}
}

func TestTelegramNotifier_CommandTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123/getUpdates":
			json.NewEncoder(w).Encode(tgUpdatesResponse{
				Ok: true,
				Result: []tgUpdate{
					{
						UpdateID: 200,
						Message: &tgMessage{
							MessageID: 1,
							Chat:      tgChat{ID: 777},
							Text:      "/slow",
						},
					},
				},
			})
		case "/bot123/sendMessage":
			w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "777")
	var hasDeadline bool
	handler := func(ctx context.Context, cmd string) string {
		_, hasDeadline = ctx.Deadline()
		return "done"
	}

	_, err = tn.PollOnce(context.Background(), 1, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	if !hasDeadline {
		t.Error("expected command context to have a deadline/timeout set")
	}
}

func TestTelegramNotifier_NotifyServerError(t *testing.T) {
	var sentPayload tgSendMessagePayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot123/sendMessage" {
			_ = json.NewDecoder(r.Body).Decode(&sentPayload)
			w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "777")
	err = tn.NotifyServerError(context.Background(), fmt.Errorf("502 Bad Gateway"))
	if err != nil {
		t.Fatalf("NotifyServerError failed: %v", err)
	}

	if !strings.Contains(sentPayload.Text, "GANGGUAN SERVER ETHOL") {
		t.Errorf("expected server error title, got: %s", sentPayload.Text)
	}
	if !strings.Contains(sentPayload.Text, "502 Bad Gateway") {
		t.Errorf("expected error message detail, got: %s", sentPayload.Text)
	}
	if !sentPayload.DisableNotification {
		t.Errorf("expected DisableNotification to be true for server error")
	}
}

func TestTelegramNotifier_NotifyServerRecovery(t *testing.T) {
	var sentPayload tgSendMessagePayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot123/sendMessage" {
			_ = json.NewDecoder(r.Body).Decode(&sentPayload)
			w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "777")
	err = tn.NotifyServerRecovery(context.Background())
	if err != nil {
		t.Fatalf("NotifyServerRecovery failed: %v", err)
	}

	if !strings.Contains(sentPayload.Text, "LAYANAN ETHOL PULIH") {
		t.Errorf("expected server recovery title, got: %s", sentPayload.Text)
	}
	if !sentPayload.DisableNotification {
		t.Errorf("expected DisableNotification to be true for server recovery")
	}
}

func TestTelegramNotifier_NotifyAuthFailure(t *testing.T) {
	var sentPayload tgSendMessagePayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot123/sendMessage" {
			_ = json.NewDecoder(r.Body).Decode(&sentPayload)
			w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "777")
	err = tn.NotifyAuthFailure(context.Background(), fmt.Errorf("401 Unauthorized"))
	if err != nil {
		t.Fatalf("NotifyAuthFailure failed: %v", err)
	}

	if !strings.Contains(sentPayload.Text, "GAGAL AUTENTIKASI") {
		t.Errorf("expected auth failure title, got: %s", sentPayload.Text)
	}
	if !strings.Contains(sentPayload.Text, "401 Unauthorized") {
		t.Errorf("expected error message detail, got: %s", sentPayload.Text)
	}
	if sentPayload.DisableNotification {
		t.Errorf("expected DisableNotification to be false for auth failure")
	}
}

func TestTelegramNotifier_NotifyStartup(t *testing.T) {
	var sentPayload tgSendMessagePayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot123/sendMessage" {
			_ = json.NewDecoder(r.Body).Decode(&sentPayload)
			w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "777")

	t.Run("auto-presence enabled", func(t *testing.T) {
		err = tn.NotifyStartup(context.Background(), StartupInfo{
			Version:      "v1.2.3",
			User:         &StartupUser{Nama: "Budi Santoso", NipNrp: "3120600001"},
			AutoPresence: true,
			WorkerCount:  4,
			TotalRecords: 10,
			TodayRecords: 2,
			ScanInterval: 30 * time.Second,
			InScanWindow: true,
		})
		if err != nil {
			t.Fatalf("NotifyStartup failed: %v", err)
		}

		if !strings.Contains(sentPayload.Text, "ETHOLD BOT AKTIF") {
			t.Errorf("expected title in payload, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "Budi Santoso") || !strings.Contains(sentPayload.Text, "3120600001") {
			t.Errorf("expected user info in payload, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "v1.2.3") {
			t.Errorf("expected version in payload, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "Auto-Presence (4 workers) [Direct Chat]") {
			t.Errorf("expected mode with direct chat in payload, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "30s (Active Session)") {
			t.Errorf("expected scan interval and mode, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "10 entri (2 hari ini)") {
			t.Errorf("expected records count, got: %s", sentPayload.Text)
		}
		if !sentPayload.DisableNotification {
			t.Errorf("expected DisableNotification to be true for NotifyStartup")
		}
	})

	t.Run("auto-presence with forum topics", func(t *testing.T) {
		tnTopics := NewTelegramNotifier(client, server.URL, "123", "777")
		tnTopics.SetThreadIDs(2, 4)
		err = tnTopics.NotifyStartup(context.Background(), StartupInfo{
			Version:      "v1.2.3",
			User:         &StartupUser{Nama: "Budi Santoso", NipNrp: "3120600001"},
			AutoPresence: true,
			WorkerCount:  4,
		})
		if err != nil {
			t.Fatalf("NotifyStartup failed: %v", err)
		}
		if !strings.Contains(sentPayload.Text, "Auto-Presence (4 workers) [Forum Topics]") {
			t.Errorf("expected mode with forum topics in payload, got: %s", sentPayload.Text)
		}
	})

	t.Run("academic-only mode", func(t *testing.T) {
		err = tn.NotifyStartup(context.Background(), StartupInfo{
			Version:      "",
			User:         nil,
			AutoPresence: false,
		})
		if err != nil {
			t.Fatalf("NotifyStartup failed: %v", err)
		}

		if !strings.Contains(sentPayload.Text, "Akademik Saja (Presensi Manual) [Direct Chat]") {
			t.Errorf("expected academic mode in payload, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "Tidak diketahui") {
			t.Errorf("expected unknown user, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "dev") {
			t.Errorf("expected default dev version, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "High Availability:</b> Nonaktif (Standalone)") {
			t.Errorf("expected standalone HA line, got: %s", sentPayload.Text)
		}
	})

	t.Run("ha disabled explicitly", func(t *testing.T) {
		err = tn.NotifyStartup(context.Background(), StartupInfo{
			Version:      "v1.0.0",
			AutoPresence: false,
			HA:           &HAStartupInfo{Enabled: false},
		})
		if err != nil {
			t.Fatalf("NotifyStartup failed: %v", err)
		}
		if !strings.Contains(sentPayload.Text, "🛡️ <b>High Availability:</b> Nonaktif (Standalone)") {
			t.Errorf("expected standalone HA line, got: %s", sentPayload.Text)
		}
	})

	t.Run("ha active with peer connected and synced state", func(t *testing.T) {
		err = tn.NotifyStartup(context.Background(), StartupInfo{
			Version:      "v1.0.0",
			AutoPresence: true,
			WorkerCount:  4,
			HA: &HAStartupInfo{
				Enabled:          true,
				Role:             "LEADER",
				Priority:         0,
				Peer:             "192.168.1.2:7400",
				PeerActive:       true,
				PeerRole:         "STANDBY",
				PeerPriority:     1,
				LastHeartbeatAge: 2 * time.Second,
				LocalStateHash:   0x1234567890ABCDEF,
				PeerStateHash:    0x1234567890ABCDEF,
				StateSynced:      true,
			},
		})
		if err != nil {
			t.Fatalf("NotifyStartup failed: %v", err)
		}
		if !strings.Contains(sentPayload.Text, "🛡️ <b>High Availability:</b> Aktif") {
			t.Errorf("expected HA aktif header, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "• <b>Peran:</b> Leader (Prioritas: 0)") {
			t.Errorf("expected peran leader, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "• <b>Peer:</b> 192.168.1.2:7400 (Standby, Prio 1, 2s lalu)") {
			t.Errorf("expected peer connected detail, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "• <b>Sinkronisasi Data:</b> Sinkron (Hash: 0x1234567890abcdef)") {
			t.Errorf("expected state synced detail, got: %s", sentPayload.Text)
		}
	})

	t.Run("ha active waiting for peer heartbeat", func(t *testing.T) {
		err = tn.NotifyStartup(context.Background(), StartupInfo{
			Version:      "v1.0.0",
			AutoPresence: true,
			HA: &HAStartupInfo{
				Enabled:        true,
				Role:           "Leader",
				Priority:       0,
				Peer:           "192.168.1.2:7400",
				PeerActive:     false,
				LocalStateHash: 0x1234567890ABCDEF,
			},
		})
		if err != nil {
			t.Fatalf("NotifyStartup failed: %v", err)
		}
		if !strings.Contains(sentPayload.Text, "• <b>Peer:</b> 192.168.1.2:7400 (Menunggu heartbeat...)") {
			t.Errorf("expected peer waiting detail, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "• <b>Sinkronisasi Data:</b> 0x1234567890abcdef (Menunggu data peer)") {
			t.Errorf("expected awaiting peer data detail, got: %s", sentPayload.Text)
		}
	})

	t.Run("ha active with state mismatch detected", func(t *testing.T) {
		err = tn.NotifyStartup(context.Background(), StartupInfo{
			Version:      "v1.0.0",
			AutoPresence: true,
			HA: &HAStartupInfo{
				Enabled:          true,
				Role:             "Leader",
				Priority:         0,
				Peer:             "192.168.1.2:7400",
				PeerActive:       true,
				PeerRole:         "Standby",
				PeerPriority:     1,
				LastHeartbeatAge: 500 * time.Millisecond,
				LocalStateHash:   0x1111111111111111,
				PeerStateHash:    0x2222222222222222,
				StateSynced:      false,
			},
		})
		if err != nil {
			t.Fatalf("NotifyStartup failed: %v", err)
		}
		if !strings.Contains(sentPayload.Text, "• <b>Peer:</b> 192.168.1.2:7400 (Standby, Prio 1, 1s lalu)") {
			t.Errorf("expected peer connected detail, got: %s", sentPayload.Text)
		}
		if !strings.Contains(sentPayload.Text, "• <b>Sinkronisasi Data:</b> ⚠️ Perbedaan terdeteksi (Lokal: 0x1111111111111111, Peer: 0x2222222222222222)") {
			t.Errorf("expected divergence detail, got: %s", sentPayload.Text)
		}
	})

	t.Run("notify starting and edit startup", func(t *testing.T) {
		var (
			sentMsgID       int64 = 555
			editedID        int64
			editedText      string
			sendCalled      bool
			editCalled      bool
			startingPayload tgSendMessagePayload
		)
		sServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/bot123/sendMessage" {
				sendCalled = true
				_ = json.NewDecoder(r.Body).Decode(&startingPayload)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":     true,
					"result": map[string]any{"message_id": sentMsgID},
				})
				return
			}
			if r.URL.Path == "/bot123/editMessageText" {
				editCalled = true
				var p tgEditMessagePayload
				_ = json.NewDecoder(r.Body).Decode(&p)
				editedID = p.MessageID
				editedText = p.Text
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
				return
			}
			http.NotFound(w, r)
		}))
		defer sServer.Close()

		sTn := NewTelegramNotifier(client, sServer.URL, "123", "777")
		msgID, err := sTn.NotifyStarting(context.Background(), StartupInfo{
			Version:      "v1.0.0",
			AutoPresence: true,
			WorkerCount:  2,
		})
		if err != nil {
			t.Fatalf("NotifyStarting failed: %v", err)
		}
		if msgID != sentMsgID {
			t.Errorf("expected msgID %d, got %d", sentMsgID, msgID)
		}
		if !sendCalled {
			t.Error("expected sendMessage to be called")
		}
		if !startingPayload.DisableNotification {
			t.Errorf("expected DisableNotification to be true for NotifyStarting")
		}

		// Now edit via NotifyStartup
		err = sTn.NotifyStartup(context.Background(), StartupInfo{
			Version:       "v1.0.0",
			User:          &StartupUser{Nama: "Budi", NipNrp: "12345"},
			AutoPresence:  true,
			WorkerCount:   2,
			EditMessageID: msgID,
		})
		if err != nil {
			t.Fatalf("NotifyStartup edit failed: %v", err)
		}
		if !editCalled {
			t.Error("expected editMessageText to be called")
		}
		if editedID != sentMsgID {
			t.Errorf("expected edited ID %d, got %d", sentMsgID, editedID)
		}
		if !strings.Contains(editedText, "ETHOLD BOT AKTIF") {
			t.Errorf("expected AKTIF in edited text, got: %s", editedText)
		}
	})
}

func TestTelegramNotifier_SendMessageIDs(t *testing.T) {
	var currentMsgID int64 = 100
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot123/sendMessage" {
			currentMsgID++
			resp := map[string]any{
				"ok": true,
				"result": map[string]any{
					"message_id": currentMsgID,
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "777")
	ids, err := tn.SendMessageIDs(context.Background(), "hello world")
	if err != nil {
		t.Fatalf("SendMessageIDs failed: %v", err)
	}
	if len(ids) != 1 || ids[0] != 101 {
		t.Fatalf("expected message ID [101], got %v", ids)
	}
}

func TestTelegramNotifier_SendMessageIDs_LargeResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot123/sendMessage" {
			// Simulate a realistic large response (>4096 bytes) for a message with entities
			padding := strings.Repeat("A", 6000)
			resp := map[string]any{
				"ok": true,
				"result": map[string]any{
					"message_id": int64(888),
					"text":       padding,
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "777")
	ids, err := tn.SendMessageIDs(context.Background(), "roster text")
	if err != nil {
		t.Fatalf("SendMessageIDs failed: %v", err)
	}
	if len(ids) != 1 || ids[0] != 888 {
		t.Fatalf("expected message ID [888], got %v", ids)
	}
}

func TestTelegramNotifier_DeleteMessages(t *testing.T) {
	var deletedBatches [][]int64
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot123/deleteMessages" {
			var payload tgDeleteMessagesPayload
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if payload.ChatID != "777" {
				http.Error(w, "bad chat_id", http.StatusBadRequest)
				return
			}
			mu.Lock()
			deletedBatches = append(deletedBatches, payload.MessageIDs)
			mu.Unlock()
			w.Write([]byte(`{"ok":true,"result":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "777")

	// 1. Test empty IDs no-op
	if err := tn.DeleteMessages(context.Background(), nil); err != nil {
		t.Fatalf("unexpected error on nil IDs: %v", err)
	}

	// 2. Test batch of 150 IDs (should chunk into 100 + 50)
	var testIDs []int64
	for i := int64(1); i <= 150; i++ {
		testIDs = append(testIDs, i)
	}
	if err := tn.DeleteMessages(context.Background(), testIDs); err != nil {
		t.Fatalf("DeleteMessages failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deletedBatches) != 2 {
		t.Fatalf("expected 2 delete batches, got %d", len(deletedBatches))
	}
	if len(deletedBatches[0]) != 100 {
		t.Errorf("expected 100 IDs in first batch, got %d", len(deletedBatches[0]))
	}
	if len(deletedBatches[1]) != 50 {
		t.Errorf("expected 50 IDs in second batch, got %d", len(deletedBatches[1]))
	}
}

func TestTelegramNotifier_SingleMessageReplacementCycle(t *testing.T) {
	var mu sync.Mutex
	var deletedBatches [][]int64
	var editedMessages []int64
	var nextBotMsgID int64 = 500

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123/getUpdates":
			// Not used by direct PollOnce test below, handled per sub-call
			w.Write([]byte(`{"ok":true,"result":[]}`))

		case "/bot123/sendMessage":
			mu.Lock()
			nextBotMsgID++
			botID := nextBotMsgID
			mu.Unlock()
			resp := map[string]any{
				"ok": true,
				"result": map[string]any{
					"message_id": botID,
				},
			}
			_ = json.NewEncoder(w).Encode(resp)

		case "/bot123/deleteMessages":
			var payload tgDeleteMessagesPayload
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			deletedBatches = append(deletedBatches, payload.MessageIDs)
			mu.Unlock()
			w.Write([]byte(`{"ok":true,"result":true}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	tn.rateLimiter = nil

	handler := func(ctx context.Context, cmd string) string {
		return "reply to " + cmd
	}

	ctx := context.Background()

	// Helper to simulate polling a single command update
	pollCommand := func(updateID, userMsgID int64, cmdText string) {
		// Prepare single-message update response directly via mocked poll
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/bot123/getUpdates":
				resp := tgUpdatesResponse{
					Ok: true,
					Result: []tgUpdate{
						{
							UpdateID: updateID,
							Message: &tgMessage{
								MessageID: userMsgID,
								Chat:      tgChat{ID: 999},
								Text:      cmdText,
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(resp)

			case "/bot123/sendMessage":
				mu.Lock()
				nextBotMsgID++
				botID := nextBotMsgID
				mu.Unlock()
				resp := map[string]any{
					"ok": true,
					"result": map[string]any{
						"message_id": botID,
					},
				}
				_ = json.NewEncoder(w).Encode(resp)

			case "/bot123/editMessageText":
				var payload tgEditMessagePayload
				_ = json.NewDecoder(r.Body).Decode(&payload)
				mu.Lock()
				editedMessages = append(editedMessages, payload.MessageID)
				mu.Unlock()
				resp := map[string]any{
					"ok": true,
					"result": map[string]any{
						"message_id": payload.MessageID,
					},
				}
				_ = json.NewEncoder(w).Encode(resp)

			case "/bot123/deleteMessages":
				var payload tgDeleteMessagesPayload
				_ = json.NewDecoder(r.Body).Decode(&payload)
				mu.Lock()
				deletedBatches = append(deletedBatches, payload.MessageIDs)
				mu.Unlock()
				w.Write([]byte(`{"ok":true,"result":true}`))

			default:
				http.NotFound(w, r)
			}
		})

		_, err := tn.PollOnce(ctx, updateID, handler)
		if err != nil {
			t.Fatalf("PollOnce failed: %v", err)
		}
		waitPendingDeletions(tn)
	}

	// Command 1 (User msg 10 -> Bot reply 501, deletes user msg 10)
	pollCommand(1, 10, "/status")
	mu.Lock()
	if len(deletedBatches) != 1 {
		t.Fatalf("expected 1 delete batch after command 1, got %d", len(deletedBatches))
	}
	if len(deletedBatches[0]) != 1 || deletedBatches[0][0] != 10 {
		t.Fatalf("expected user msg 10 deleted, got %v", deletedBatches[0])
	}
	if len(editedMessages) != 0 {
		t.Fatalf("expected 0 edited messages on command 1, got %d", len(editedMessages))
	}
	mu.Unlock()

	// Command 2 (User msg 20 -> Edits bot msg 501 in place, deletes user msg 20)
	pollCommand(2, 20, "/ping")
	mu.Lock()
	if len(deletedBatches) != 2 {
		t.Fatalf("expected 2 delete batches after command 2, got %d", len(deletedBatches))
	}
	batch2 := deletedBatches[1]
	if len(batch2) != 1 || batch2[0] != 20 {
		t.Fatalf("expected [20] deleted, got %v", batch2)
	}
	if len(editedMessages) != 1 || editedMessages[0] != 501 {
		t.Fatalf("expected msg 501 edited, got %v", editedMessages)
	}
	mu.Unlock()

	// Command 3 (User msg 30 -> Edits bot msg 501 in place, deletes user msg 30)
	pollCommand(3, 30, "/help")
	mu.Lock()
	if len(deletedBatches) != 3 {
		t.Fatalf("expected 3 delete batches after command 3, got %d", len(deletedBatches))
	}
	batch3 := deletedBatches[2]
	if len(batch3) != 1 || batch3[0] != 30 {
		t.Fatalf("expected [30] deleted, got %v", batch3)
	}
	if len(editedMessages) != 2 || editedMessages[1] != 501 {
		t.Fatalf("expected msg 501 edited on command 3, got %v", editedMessages)
	}
	mu.Unlock()
}

func TestTelegramNotifier_InstantUserPromptDeletion(t *testing.T) {
	var mu sync.Mutex
	var order []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123/getUpdates":
			w.Write([]byte(`{"ok":true,"result":[]}`))
		case "/bot123/sendMessage":
			mu.Lock()
			order = append(order, "send")
			mu.Unlock()
			resp := map[string]any{
				"ok":     true,
				"result": map[string]any{"message_id": 999},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/bot123/deleteMessages":
			mu.Lock()
			order = append(order, "delete")
			mu.Unlock()
			w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	tn.rateLimiter = nil

	handler := func(ctx context.Context, cmd string) string {
		time.Sleep(20 * time.Millisecond)
		return "reply: " + cmd
	}

	ctx := context.Background()
	pollCommand := func(updateID, userMsgID int64) {
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/bot123/getUpdates":
				resp := tgUpdatesResponse{
					Ok: true,
					Result: []tgUpdate{
						{
							UpdateID: updateID,
							Message: &tgMessage{
								MessageID: userMsgID,
								Chat:      tgChat{ID: 999},
								Text:      "/test",
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(resp)
			case "/bot123/sendMessage":
				mu.Lock()
				order = append(order, "send")
				mu.Unlock()
				resp := map[string]any{
					"ok":     true,
					"result": map[string]any{"message_id": 999},
				}
				_ = json.NewEncoder(w).Encode(resp)
			case "/bot123/deleteMessages":
				mu.Lock()
				order = append(order, "delete")
				mu.Unlock()
				w.Write([]byte(`{"ok":true,"result":true}`))
			default:
				http.NotFound(w, r)
			}
		})

		_, err := tn.PollOnce(ctx, updateID, handler)
		if err != nil {
			t.Fatalf("PollOnce failed: %v", err)
		}
		waitPendingDeletions(tn)
	}

	pollCommand(1, 10)

	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 {
		t.Fatalf("expected [delete, send], got %v", order)
	}
	if order[0] != "delete" || order[1] != "send" {
		t.Fatalf("expected delete before send, got order: %v", order)
	}
}

func TestTelegramNotifier_PollOnce_TextAlias(t *testing.T) {
	var (
		mu          sync.Mutex
		lastHandled string
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123/getUpdates":
			resp := tgUpdatesResponse{
				Ok: true,
				Result: []tgUpdate{
					{
						UpdateID: 1,
						Message: &tgMessage{
							MessageID: 10,
							Chat:      tgChat{ID: 999},
							Text:      "📅 Jadwal",
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/bot123/sendMessage":
			w.Write([]byte(`{"ok":true,"result":{"message_id":101}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	handler := func(ctx context.Context, cmd string) string {
		mu.Lock()
		lastHandled = cmd
		mu.Unlock()
		return "schedule response"
	}

	_, err = tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}

	mu.Lock()
	handled := lastHandled
	mu.Unlock()

	if handled != "/jadwal" {
		t.Errorf("expected handler to receive /jadwal for '📅 Jadwal', got %q", handled)
	}
}

func TestTelegramNotifier_InlineKeyboard(t *testing.T) {
	var (
		mu          sync.Mutex
		lastPayload map[string]any
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123/getUpdates":
			resp := tgUpdatesResponse{
				Ok: true,
				Result: []tgUpdate{
					{
						UpdateID: 1,
						Message: &tgMessage{
							MessageID: 10,
							Chat:      tgChat{ID: 999},
							Text:      "/help",
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/bot123/sendMessage":
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			lastPayload = payload
			mu.Unlock()
			w.Write([]byte(`{"ok":true,"result":{"message_id":100}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	buttons := [][]InlineButton{
		{{Text: "📅 Jadwal", Data: "/jadwal"}, {Text: "📝 Tugas", Data: "/tugas"}},
		{{Text: "ℹ️ Status", Data: "/status"}, {Text: "❓ Bantuan", Data: "/help"}},
	}
	tn.SetInlineKeyboard(buttons)

	// 1. Interactive reply in PollOnce should include inline_keyboard markup
	handler := func(ctx context.Context, cmd string) string {
		return "help menu"
	}
	_, err = tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}

	mu.Lock()
	markup, ok := lastPayload["reply_markup"].(map[string]any)
	if !ok {
		t.Fatalf("expected reply_markup in PollOnce payload, got %v", lastPayload)
	}
	inlineRows, ok := markup["inline_keyboard"].([]any)
	if !ok || len(inlineRows) != 2 {
		t.Fatalf("expected 2 inline keyboard rows, got %v", markup["inline_keyboard"])
	}
	row0 := inlineRows[0].([]any)
	btn0 := row0[0].(map[string]any)
	btn1 := row0[1].(map[string]any)
	if btn0["text"] != "📅 Jadwal" || btn0["callback_data"] != "/jadwal" {
		t.Errorf("unexpected button 0 in row 0: %v", btn0)
	}
	if btn1["text"] != "📝 Tugas" || btn1["callback_data"] != "/tugas" {
		t.Errorf("unexpected button 1 in row 0: %v", btn1)
	}
	lastPayload = nil
	mu.Unlock()

	// 2. Clear inline keyboard and verify reply markup is omitted
	tn.SetInlineKeyboard(nil)
	_, err = tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}

	mu.Lock()
	if _, ok := lastPayload["reply_markup"]; ok {
		t.Errorf("expected reply_markup to be omitted after SetInlineKeyboard(nil), got %v", lastPayload["reply_markup"])
	}
	mu.Unlock()
}

func TestTelegramNotifier_PollOnce_CallbackQuery(t *testing.T) {
	var (
		mu              sync.Mutex
		answeredQueryID string
		lastHandledCmd  string
		lastEditPayload map[string]any
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123/getUpdates":
			resp := tgUpdatesResponse{
				Ok: true,
				Result: []tgUpdate{
					{
						UpdateID: 10,
						CallbackQuery: &tgCallbackQuery{
							ID:   "cb_query_999",
							From: tgUser{ID: 999},
							Message: &tgMessage{
								MessageID: 50,
								Chat:      tgChat{ID: 999},
								Text:      "previous bot menu",
							},
							Data: "/jadwal",
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/bot123/answerCallbackQuery":
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			answeredQueryID, _ = payload["callback_query_id"].(string)
			mu.Unlock()
			w.Write([]byte(`{"ok":true,"result":true}`))
		case "/bot123/editMessageText":
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			lastEditPayload = payload
			mu.Unlock()
			w.Write([]byte(`{"ok":true,"result":{"message_id":50}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	handler := func(ctx context.Context, cmd string) string {
		mu.Lock()
		lastHandledCmd = cmd
		mu.Unlock()
		return "jadwal response"
	}

	nextOffset, err := tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	if nextOffset != 11 {
		t.Errorf("expected nextOffset to be 11, got %d", nextOffset)
	}

	mu.Lock()
	defer mu.Unlock()

	if answeredQueryID != "cb_query_999" {
		t.Errorf("expected answerCallbackQuery with cb_query_999, got %q", answeredQueryID)
	}
	if lastHandledCmd != "/jadwal" {
		t.Errorf("expected handled cmd /jadwal, got %q", lastHandledCmd)
	}
	if lastEditPayload == nil || lastEditPayload["text"] != "jadwal response" {
		t.Errorf("expected edit message 'jadwal response', got %v", lastEditPayload)
	}
	if mid, ok := lastEditPayload["message_id"].(float64); !ok || int64(mid) != 50 {
		t.Errorf("expected edit message_id 50, got %v", lastEditPayload["message_id"])
	}
}

func TestTelegramNotifier_PollOnce_CallbackQuery_Unauthorized(t *testing.T) {
	var (
		mu              sync.Mutex
		answeredQueryID string
		handlerCalled   bool
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123/getUpdates":
			resp := tgUpdatesResponse{
				Ok: true,
				Result: []tgUpdate{
					{
						UpdateID: 15,
						CallbackQuery: &tgCallbackQuery{
							ID:   "cb_unauth",
							From: tgUser{ID: 777}, // unauthorized chat/user
							Message: &tgMessage{
								MessageID: 50,
								Chat:      tgChat{ID: 777},
								Text:      "previous bot menu",
							},
							Data: "/jadwal",
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/bot123/answerCallbackQuery":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			answeredQueryID, _ = payload["callback_query_id"].(string)
			mu.Unlock()
			w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	handler := func(ctx context.Context, cmd string) string {
		mu.Lock()
		handlerCalled = true
		mu.Unlock()
		return "should not be called"
	}

	_, err = tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if handlerCalled {
		t.Errorf("expected handler not to be called for unauthorized callback query")
	}
	if answeredQueryID != "" {
		t.Errorf("expected unauthorized callback query not to be answered, got %q", answeredQueryID)
	}
}

func TestTelegramNotifier_EditMessageText(t *testing.T) {
	var (
		mu          sync.Mutex
		lastPayload tgEditMessagePayload
		attempts    int
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot123/editMessageText" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		attempts++
		curAttempt := attempts
		mu.Unlock()

		if curAttempt == 1 {
			// First attempt returns 429
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`))
			return
		}

		var payload tgEditMessagePayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		lastPayload = payload
		mu.Unlock()
		w.Write([]byte(`{"ok":true,"result":{"message_id":100}}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	markup := &tgInlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{{Text: "btn1", Data: "/btn1"}},
		},
	}

	err = tn.EditMessageText(context.Background(), 100, "updated text", markup)
	if err != nil {
		t.Fatalf("EditMessageText failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if attempts != 2 {
		t.Errorf("expected 2 attempts due to 429 retry, got %d", attempts)
	}
	if lastPayload.MessageID != 100 {
		t.Errorf("expected MessageID 100, got %d", lastPayload.MessageID)
	}
	if lastPayload.Text != "updated text" {
		t.Errorf("expected Text 'updated text', got %q", lastPayload.Text)
	}
	if lastPayload.ReplyMarkup == nil {
		t.Errorf("expected ReplyMarkup to be present")
	}
}

func TestTelegramNotifier_EditMessageText_MessageNotModified(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot123/editMessageText" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message"}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	err = tn.EditMessageText(context.Background(), 100, "identical text", nil)
	if err != nil {
		t.Fatalf("expected message is not modified to return nil, got %v", err)
	}
}

func TestTelegramNotifier_ThreadRouting(t *testing.T) {
	var sentPayload tgSendMessagePayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot123/sendMessage" {
			_ = json.NewDecoder(r.Body).Decode(&sentPayload)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	tn.SetThreadIDs(100, 200)

	// SendMessage should route to notifThreadID (200)
	if err := tn.SendMessage(context.Background(), "notif text"); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	if sentPayload.MessageThreadID != 200 {
		t.Errorf("expected MessageThreadID 200, got %d", sentPayload.MessageThreadID)
	}

	// SendMessageIDsWithMarkupToThread can override thread
	if _, err := tn.SendMessageIDsWithMarkupToThread(context.Background(), "custom thread text", nil, 555); err != nil {
		t.Fatalf("SendMessageIDsWithMarkupToThread failed: %v", err)
	}
	if sentPayload.MessageThreadID != 555 {
		t.Errorf("expected MessageThreadID 555, got %d", sentPayload.MessageThreadID)
	}

	// SendSilentMessage should route to notifThreadID (200) with silent=true
	if err := tn.SendSilentMessage(context.Background(), "silent text"); err != nil {
		t.Fatalf("SendSilentMessage failed: %v", err)
	}
	if sentPayload.MessageThreadID != 200 || !sentPayload.DisableNotification {
		t.Errorf("expected MessageThreadID 200 and silent=true, got thread=%d silent=%v", sentPayload.MessageThreadID, sentPayload.DisableNotification)
	}

	// SendSilentMessageIDs should route to notifThreadID with silent=true
	ids, err := tn.SendSilentMessageIDs(context.Background(), "silent ids text")
	if err != nil {
		t.Fatalf("SendSilentMessageIDs failed: %v", err)
	}
	if len(ids) == 0 || sentPayload.MessageThreadID != 200 || !sentPayload.DisableNotification {
		t.Errorf("expected IDs, MessageThreadID 200 and silent=true, got ids=%v thread=%d silent=%v", ids, sentPayload.MessageThreadID, sentPayload.DisableNotification)
	}

	// SendSilentMessageToThread can override thread with silent=true
	if err := tn.SendSilentMessageToThread(context.Background(), "silent custom thread", 777); err != nil {
		t.Fatalf("SendSilentMessageToThread failed: %v", err)
	}
	if sentPayload.MessageThreadID != 777 || !sentPayload.DisableNotification {
		t.Errorf("expected MessageThreadID 777 and silent=true, got thread=%d silent=%v", sentPayload.MessageThreadID, sentPayload.DisableNotification)
	}
}

func TestTelegramNotifier_PollOnce_TopicFilter(t *testing.T) {
	var (
		pollCount   int
		sentReply   tgSendMessagePayload
		answeredCBs []tgAnswerCallbackPayload
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/bot123/getUpdates":
			pollCount++
			if pollCount == 1 {
				// 1: Message in wrong topic (thread 999)
				// 2: Message in correct topic (thread 100)
				// 3: Callback in wrong topic (thread 999)
				// 4: Message in notif topic (thread 200)
				// 5: Callback in notif topic (thread 200)
				resp := tgUpdatesResponse{
					Ok: true,
					Result: []tgUpdate{
						{
							UpdateID: 1,
							Message: &tgMessage{
								MessageID:       10,
								Chat:            tgChat{ID: 888},
								Text:            "/help",
								MessageThreadID: 999,
							},
						},
						{
							UpdateID: 2,
							Message: &tgMessage{
								MessageID:       11,
								Chat:            tgChat{ID: 888},
								Text:            "/help",
								MessageThreadID: 100,
							},
						},
						{
							UpdateID: 3,
							CallbackQuery: &tgCallbackQuery{
								ID:   "cb-1",
								From: tgUser{ID: 888},
								Message: &tgMessage{
									MessageID:       12,
									Chat:            tgChat{ID: 888},
									MessageThreadID: 999,
								},
								Data: "/status",
							},
						},
						{
							UpdateID: 4,
							Message: &tgMessage{
								MessageID:       13,
								Chat:            tgChat{ID: 888},
								Text:            "/status",
								MessageThreadID: 200,
							},
						},
						{
							UpdateID: 5,
							CallbackQuery: &tgCallbackQuery{
								ID:   "cb-2",
								From: tgUser{ID: 888},
								Message: &tgMessage{
									MessageID:       14,
									Chat:            tgChat{ID: 888},
									MessageThreadID: 200,
								},
								Data: "/status",
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			_ = json.NewEncoder(w).Encode(tgUpdatesResponse{Ok: true, Result: nil})
		case "/bot123/sendMessage":
			_ = json.NewDecoder(r.Body).Decode(&sentReply)
			w.Write([]byte(`{"ok":true,"result":{"message_id":50}}`))
		case "/bot123/answerCallbackQuery":
			var cb tgAnswerCallbackPayload
			_ = json.NewDecoder(r.Body).Decode(&cb)
			answeredCBs = append(answeredCBs, cb)
			w.Write([]byte(`{"ok":true,"result":true}`))
		case "/bot123/deleteMessages":
			w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "888")
	tn.SetThreadIDs(100, 200)

	var handledCmds []string
	handler := func(ctx context.Context, cmd string) string {
		handledCmds = append(handledCmds, cmd)
		return "Handled: " + cmd
	}

	nextOffset, err := tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	waitPendingDeletions(tn)

	if nextOffset != 6 {
		t.Errorf("expected nextOffset 6, got %d", nextOffset)
	}
	if len(handledCmds) != 1 || handledCmds[0] != "/help" {
		t.Errorf("expected only 1 command handled (/help), got %v", handledCmds)
	}
	if sentReply.MessageThreadID != 100 {
		t.Errorf("expected reply in thread 100, got %d", sentReply.MessageThreadID)
	}
	if len(answeredCBs) != 2 {
		t.Fatalf("expected 2 callback queries answered, got %d", len(answeredCBs))
	}
	if answeredCBs[0].CallbackQueryID != "cb-1" || !strings.Contains(answeredCBs[0].Text, "topik perintah") {
		t.Errorf("expected cb-1 warning about topic perintah, got %+v", answeredCBs[0])
	}
	if answeredCBs[1].CallbackQueryID != "cb-2" || !strings.Contains(answeredCBs[1].Text, "topik notifikasi") {
		t.Errorf("expected cb-2 warning about topic notifikasi, got %+v", answeredCBs[1])
	}
}

func TestTelegramNotifier_PollOnce_NotificationTopicRejected_ZeroCommandThreadID(t *testing.T) {
	var (
		pollCount  int
		sentReply  tgSendMessagePayload
		answeredCB tgAnswerCallbackPayload
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/bot123/getUpdates":
			pollCount++
			if pollCount == 1 {
				resp := tgUpdatesResponse{
					Ok: true,
					Result: []tgUpdate{
						{
							UpdateID: 1,
							Message: &tgMessage{
								MessageID:       10,
								Chat:            tgChat{ID: 888},
								Text:            "/ping",
								MessageThreadID: 0,
							},
						},
						{
							UpdateID: 2,
							Message: &tgMessage{
								MessageID:       11,
								Chat:            tgChat{ID: 888},
								Text:            "/status",
								MessageThreadID: 200,
							},
						},
						{
							UpdateID: 3,
							CallbackQuery: &tgCallbackQuery{
								ID:   "cb-notif",
								From: tgUser{ID: 888},
								Message: &tgMessage{
									MessageID:       12,
									Chat:            tgChat{ID: 888},
									MessageThreadID: 200,
								},
								Data: "/status",
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			_ = json.NewEncoder(w).Encode(tgUpdatesResponse{Ok: true, Result: nil})
		case "/bot123/sendMessage":
			_ = json.NewDecoder(r.Body).Decode(&sentReply)
			w.Write([]byte(`{"ok":true,"result":{"message_id":50}}`))
		case "/bot123/answerCallbackQuery":
			_ = json.NewDecoder(r.Body).Decode(&answeredCB)
			w.Write([]byte(`{"ok":true,"result":true}`))
		case "/bot123/deleteMessages":
			w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "888")
	tn.SetThreadIDs(0, 200)

	var handledCmds []string
	handler := func(ctx context.Context, cmd string) string {
		handledCmds = append(handledCmds, cmd)
		return "Handled: " + cmd
	}

	nextOffset, err := tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	waitPendingDeletions(tn)

	if nextOffset != 4 {
		t.Errorf("expected nextOffset 4, got %d", nextOffset)
	}
	if len(handledCmds) != 1 || handledCmds[0] != "/ping" {
		t.Errorf("expected only /ping handled, got %v", handledCmds)
	}
	if sentReply.MessageThreadID != 0 {
		t.Errorf("expected reply in general thread 0, got %d", sentReply.MessageThreadID)
	}
	if answeredCB.CallbackQueryID != "cb-notif" || !strings.Contains(answeredCB.Text, "topik notifikasi") {
		t.Errorf("expected cb-notif warning about topic notifikasi, got %+v", answeredCB)
	}
}

func TestTelegramNotifier_PinChatMessage(t *testing.T) {
	var (
		mu          sync.Mutex
		lastPayload tgPinChatMessagePayload
		returnErr   bool
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot123/pinChatMessage" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if returnErr {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: message to pin not found"}`))
			return
		}
		var payload tgPinChatMessagePayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lastPayload = payload
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")

	// 1. Success
	err = tn.PinChatMessage(context.Background(), 42)
	if err != nil {
		t.Fatalf("PinChatMessage failed: %v", err)
	}
	mu.Lock()
	if lastPayload.ChatID != "999" || lastPayload.MessageID != 42 || !lastPayload.DisableNotification {
		t.Errorf("unexpected payload: %+v", lastPayload)
	}
	mu.Unlock()

	// 2. API error handling
	mu.Lock()
	returnErr = true
	mu.Unlock()
	err = tn.PinChatMessage(context.Background(), 99)
	if err == nil || !strings.Contains(err.Error(), "message to pin not found") {
		t.Errorf("expected error containing 'message to pin not found', got %v", err)
	}

	// 3. No-op on empty token, chatID, or messageID <= 0
	emptyTN := NewTelegramNotifier(client, server.URL, "", "")
	if err := emptyTN.PinChatMessage(context.Background(), 42); err != nil {
		t.Errorf("expected nil for empty credentials, got %v", err)
	}
	if err := tn.PinChatMessage(context.Background(), 0); err != nil {
		t.Errorf("expected nil for messageID 0, got %v", err)
	}
	if err := tn.PinChatMessage(context.Background(), -1); err != nil {
		t.Errorf("expected nil for negative messageID, got %v", err)
	}
}

func TestTelegramNotifier_DirectChatPinning(t *testing.T) {
	var (
		mu         sync.Mutex
		pinnedMsgs []int64
		failEdit   bool
		currentBot int64 = 500
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		switch r.URL.Path {
		case "/bot123/getUpdates":
			resp := map[string]any{
				"ok": true,
				"result": []map[string]any{
					{
						"update_id": 1,
						"message": map[string]any{
							"message_id": 10,
							"chat":       map[string]any{"id": 999},
							"text":       "/status",
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)

		case "/bot123/sendMessage":
			currentBot++
			resp := map[string]any{
				"ok": true,
				"result": map[string]any{
					"message_id": currentBot,
				},
			}
			_ = json.NewEncoder(w).Encode(resp)

		case "/bot123/editMessageText":
			if failEdit {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"ok":false,"description":"message cannot be edited"}`))
				return
			}
			var payload tgEditMessagePayload
			_ = json.NewDecoder(r.Body).Decode(&payload)
			resp := map[string]any{
				"ok": true,
				"result": map[string]any{
					"message_id": payload.MessageID,
				},
			}
			_ = json.NewEncoder(w).Encode(resp)

		case "/bot123/pinChatMessage":
			var payload tgPinChatMessagePayload
			_ = json.NewDecoder(r.Body).Decode(&payload)
			pinnedMsgs = append(pinnedMsgs, payload.MessageID)
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))

		case "/bot123/deleteMessages":
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	handler := func(ctx context.Context, cmd string) string {
		return "status response"
	}

	// 1. Direct chat mode: first command sends new bot message -> pins it
	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	_, err = tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	waitPendingDeletions(tn)

	mu.Lock()
	if len(pinnedMsgs) != 1 || pinnedMsgs[0] != 501 {
		t.Fatalf("expected pinned message [501], got %v", pinnedMsgs)
	}
	mu.Unlock()

	// 2. Second command edits active message in-place -> does NOT re-pin
	_, err = tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce second call failed: %v", err)
	}
	waitPendingDeletions(tn)

	mu.Lock()
	if len(pinnedMsgs) != 1 {
		t.Fatalf("expected pinned message count still 1, got %v", pinnedMsgs)
	}
	mu.Unlock()

	// 3. Third command fails edit and sends new message -> pins new message
	mu.Lock()
	failEdit = true
	mu.Unlock()

	_, err = tn.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce third call failed: %v", err)
	}
	waitPendingDeletions(tn)

	mu.Lock()
	if len(pinnedMsgs) != 2 || pinnedMsgs[1] != 502 {
		t.Fatalf("expected pinned messages [501, 502], got %v", pinnedMsgs)
	}
	mu.Unlock()

	// 4. Forum topics mode: should NOT pin
	tnForum := NewTelegramNotifier(client, server.URL, "123", "999")
	tnForum.SetThreadIDs(100, 200)

	mu.Lock()
	pinnedMsgs = nil
	failEdit = false
	mu.Unlock()

	_, err = tnForum.PollOnce(context.Background(), 0, handler)
	if err != nil {
		t.Fatalf("PollOnce forum call failed: %v", err)
	}
	waitPendingDeletions(tnForum)

	mu.Lock()
	if len(pinnedMsgs) != 0 {
		t.Fatalf("expected 0 pinned messages in forum mode, got %v", pinnedMsgs)
	}
	mu.Unlock()
}

func TestTelegramNotifier_DirectChatPinning_CircuitBreaker(t *testing.T) {
	var (
		mu           sync.Mutex
		pinAttempts  int
		currentBotID int64
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		switch r.URL.Path {
		case "/bot123/getUpdates":
			resp := map[string]any{
				"ok": true,
				"result": []map[string]any{
					{
						"update_id": 1,
						"message": map[string]any{
							"message_id": 10,
							"chat":       map[string]any{"id": 999},
							"text":       "/status",
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)

		case "/bot123/sendMessage":
			currentBotID++
			resp := map[string]any{
				"ok": true,
				"result": map[string]any{
					"message_id": currentBotID,
				},
			}
			_ = json.NewEncoder(w).Encode(resp)

		case "/bot123/pinChatMessage":
			pinAttempts++
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: not enough rights to pin"}`))

		case "/bot123/deleteMessages":
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "123", "999")
	tn.rateLimiter = nil // bypass rate limiter to test circuit breaker directly
	handler := func(ctx context.Context, cmd string) string {
		return "status response"
	}

	// Run commands past maxPinFailures (3)
	for i := 0; i < 5; i++ {
		_, err := tn.PollOnce(context.Background(), 0, handler)
		if err != nil {
			t.Fatalf("PollOnce call %d failed: %v", i+1, err)
		}
		waitPendingDeletions(tn)
	}

	mu.Lock()
	defer mu.Unlock()
	if pinAttempts != maxPinFailures {
		t.Fatalf("expected exactly %d pin attempts before circuit breaker tripped, got %d", maxPinFailures, pinAttempts)
	}
}

func TestTelegramNotifier_StartCommandPoller_ShutdownWait(t *testing.T) {
	tn := NewTelegramNotifier(nil, "", "token", "123")
	var deleted atomic.Bool
	tn.deleteWg.Add(1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		deleted.Store(true)
		tn.deleteWg.Done()
	}()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	tn.StartCommandPoller(ctx, func(ctx context.Context, cmd string) string { return "" })
	if !deleted.Load() {
		t.Error("expected StartCommandPoller to wait for pending background work on shutdown")
	}
}

func TestTelegramNotifier_PollOnce_Conflict409(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"ok":false,"error_code":409,"description":"Conflict: terminated by other getUpdates req"}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}
	tn := NewTelegramNotifier(client, server.URL, "token", "123")

	_, pollErr := tn.PollOnce(t.Context(), 0, func(_ context.Context, cmd string) string { return "" })
	if pollErr == nil {
		t.Fatal("expected error on 409 response")
	}
	if !errors.Is(pollErr, errPollConflict) {
		t.Errorf("expected errPollConflict, got: %v", pollErr)
	}
}

func TestTelegramNotifier_StartCommandPoller_Conflict409_DebugLog(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"ok":false,"error_code":409,"description":"Conflict"}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}
	tn := NewTelegramNotifier(client, server.URL, "token", "123")

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	tn.StartCommandPoller(ctx, func(_ context.Context, cmd string) string { return "" })

	if c := calls.Load(); c == 0 {
		t.Error("expected at least one poll attempt")
	}
}

func BenchmarkTelegram_SplitMessage(b *testing.B) {
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		sb.WriteString("Line ")
		sb.WriteString(fmt.Sprintf("%d: This is a sample Telegram message line with some formatting details\n", i))
	}
	text := sb.String()

	b.ResetTimer()
	for b.Loop() {
		_ = splitMessage(text, maxTelegramMessageLen)
	}
}

func BenchmarkTelegram_SendMessageIDs(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true,"result":{"message_id":123}}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		b.Fatal(err)
	}
	tn := NewTelegramNotifier(client, server.URL, "token", "123")
	ctx := context.Background()
	msg := "Hello Telegram Notification Bench"

	b.ResetTimer()
	for b.Loop() {
		_, _ = tn.SendMessageIDs(ctx, msg)
	}
}

func TestTelegramNotifier_NotifyPresenceSuccess(t *testing.T) {
	var sentPayload tgSendMessagePayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot12345/sendMessage" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&sentPayload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	tn := NewTelegramNotifier(client, server.URL, "12345", "999888")
	ctx := context.Background()

	err = tn.NotifyPresenceSuccess(ctx, "Matematika Diskrit", "Dr. Budi", "key-999", "Presensi berhasil")
	if err != nil {
		t.Fatalf("notify presence success err: %v", err)
	}

	if sentPayload.ChatID != "999888" {
		t.Errorf("expected chat id 999888, got %s", sentPayload.ChatID)
	}
	if sentPayload.ParseMode != "HTML" {
		t.Errorf("expected HTML parse mode, got %s", sentPayload.ParseMode)
	}
}

func TestTelegramNotifier_EditFallbackPreservesActiveMsgOnSendFailure(t *testing.T) {
	var (
		mu             sync.Mutex
		failEdit       atomic.Bool
		failSend       atomic.Bool
		deletedBatches [][]int64
		editedIDs      []int64
		nextUpdate     atomic.Int64
	)

	var currentHandler http.HandlerFunc
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		currentHandler(w, r)
	}))
	defer server.Close()

	currentHandler = func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot123/getUpdates":
			uid := nextUpdate.Load()
			resp := tgUpdatesResponse{
				Ok: true,
				Result: []tgUpdate{
					{
						UpdateID: uid,
						Message: &tgMessage{
							MessageID: uid * 10,
							Chat:      tgChat{ID: 777},
							Text:      "/status",
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/bot123/editMessageText":
			var payload tgEditMessagePayload
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if failEdit.Load() {
				http.Error(w, `{"ok":false,"description":"Bad Request: transient"}`, http.StatusBadRequest)
				return
			}
			mu.Lock()
			editedIDs = append(editedIDs, payload.MessageID)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": map[string]any{"message_id": payload.MessageID},
			})
		case "/bot123/sendMessage":
			if failSend.Load() {
				http.Error(w, `{"ok":false,"description":"Internal Server Error"}`, http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": map[string]any{"message_id": 501},
			})
		case "/bot123/deleteMessages":
			var payload tgDeleteMessagesPayload
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			deletedBatches = append(deletedBatches, payload.MessageIDs)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			http.NotFound(w, r)
		}
	}

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}
	tn := NewTelegramNotifier(client, server.URL, "123", "777")
	tn.rateLimiter = nil
	ctx := context.Background()
	cmdHandler := func(ctx context.Context, cmd string) string { return "ok" }

	// 1. Initial command creates activeMsgID 501
	nextUpdate.Store(1)
	if _, err := tn.PollOnce(ctx, 1, cmdHandler); err != nil {
		t.Fatal(err)
	}
	waitPendingDeletions(tn)

	// 2. Edit fails AND fallback send fails -> must NOT delete 501 or clear activeMsgID
	failEdit.Store(true)
	failSend.Store(true)
	nextUpdate.Store(2)
	if _, err := tn.PollOnce(ctx, 2, cmdHandler); err != nil {
		t.Fatal(err)
	}
	waitPendingDeletions(tn)

	mu.Lock()
	for _, batch := range deletedBatches {
		for _, id := range batch {
			if id == 501 {
				t.Fatalf("expected activeMsgID 501 NOT to be deleted when fallback send fails")
			}
		}
	}
	mu.Unlock()

	tn.activeMu.Lock()
	gotActive := tn.activeMsgID
	tn.activeMu.Unlock()
	if gotActive != 501 {
		t.Fatalf("expected activeMsgID to remain 501, got %d", gotActive)
	}

	// 3. Edit recovers -> edits existing 501 in place
	failEdit.Store(false)
	failSend.Store(false)
	nextUpdate.Store(3)
	if _, err := tn.PollOnce(ctx, 3, cmdHandler); err != nil {
		t.Fatal(err)
	}
	waitPendingDeletions(tn)

	mu.Lock()
	if len(editedIDs) != 1 || editedIDs[0] != 501 {
		t.Fatalf("expected message 501 to be edited on recovery, got %v", editedIDs)
	}
	mu.Unlock()
}
