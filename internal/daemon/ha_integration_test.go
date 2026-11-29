package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repinger/ethold/internal/ha"
)

func getFreeUDPPort(t testing.TB) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("get free udp port: %v", err)
	}
	addr := l.LocalAddr().String()
	_ = l.Close()
	return addr
}

func setupMockETHOLServer(t testing.TB, submissions *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/auth/cas-redirect":
			http.Redirect(w, r, "/cas/login?service=test", http.StatusFound)
		case "/cas/login":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, `<form id="fm1" action="/cas/login?service=test" method="post"><input type="hidden" name="lt" value="LT-1"/><input type="text" name="username"/><input type="password" name="password"/></form>`)
				return
			}
			http.Redirect(w, r, "/api/auth/validasi-token", http.StatusFound)
		case "/api/auth/validasi-token":
			w.Write([]byte(`{"nomor":1001,"nama":"HA Student","nipnrp":"3120600001"}`))
		case "/api/auth/refresh":
			w.WriteHeader(http.StatusOK)
		case "/api/auth/config":
			json.NewEncoder(w).Encode(map[string]any{"tahun_aktif": 2024, "semester_aktif": 1})
		case "/api/kuliah":
			json.NewEncoder(w).Encode([]map[string]any{{
				"nomor":        101,
				"jenis_schema": 1,
				"dosen":        "Dr. HA",
				"matakuliah":   "Sistem Terdistribusi",
			}})
		case "/api/presensi/aktif-kuliah":
			json.NewEncoder(w).Encode([]map[string]any{{"key": "ha-session-key"}})
		case "/api/presensi/mahasiswa":
			submissions.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"sukses": true, "pesan": "Berhasil"})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestHAFullLifecycleAndFailover(t *testing.T) {
	var submissions atomic.Int32
	server := setupMockETHOLServer(t, &submissions)
	defer server.Close()

	clientA, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}
	clientB, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	statePathA := filepath.Join(dir, "state_a.json")
	statePathB := filepath.Join(dir, "state_b.json")

	stateA, err := NewStateManager(statePathA)
	if err != nil {
		t.Fatal(err)
	}
	stateB, err := NewStateManager(statePathB)
	if err != nil {
		t.Fatal(err)
	}

	authA := NewAuthManager(clientA, server.URL, "user", "pass")
	authB := NewAuthManager(clientB, server.URL, "user", "pass")

	coursesA := NewCourseManager(clientA, server.URL, 5*time.Minute)
	coursesB := NewCourseManager(clientB, server.URL, 5*time.Minute)

	presenceA := NewPresenceEngine(clientA, server.URL)
	presenceB := NewPresenceEngine(clientB, server.URL)

	scannerA := NewScanner(authA, coursesA, presenceA, nil, stateA, nil, 1)
	scannerA.minDelay, scannerA.maxDelay = 0, 0
	scannerA.minStagger, scannerA.maxStagger = 0, 0

	scannerB := NewScanner(authB, coursesB, presenceB, nil, stateB, nil, 1)
	scannerB.minDelay, scannerB.maxDelay = 0, 0
	scannerB.minStagger, scannerB.maxStagger = 0, 0

	addrA := getFreeUDPPort(t)
	addrB := getFreeUDPPort(t)
	secret := "ha-test-secret"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Instance A: priority 0 (winner)
	electorA := ha.NewElector(ha.ElectorConfig{
		Bind:              addrA,
		Peer:              addrB,
		Secret:            secret,
		Priority:          0,
		HeartbeatInterval: 30 * time.Millisecond,
		FailoverTimeout:   120 * time.Millisecond,
		OnPromote: func() {
			scannerA.SetPaused(false)
		},
		OnDemote: func() {
			scannerA.SetPaused(true)
		},
	})
	scannerA.SetLeaderGate(func() bool { return electorA.IsLeader() })
	scannerA.SetPaused(true)

	// Instance B: priority 1 (standby)
	electorB := ha.NewElector(ha.ElectorConfig{
		Bind:              addrB,
		Peer:              addrA,
		Secret:            secret,
		Priority:          1,
		HeartbeatInterval: 30 * time.Millisecond,
		FailoverTimeout:   120 * time.Millisecond,
		OnPromote: func() {
			scannerB.SetPaused(false)
		},
		OnDemote: func() {
			scannerB.SetPaused(true)
		},
	})
	scannerB.SetLeaderGate(func() bool { return electorB.IsLeader() })
	scannerB.SetPaused(true)

	ctxA, cancelA := context.WithCancel(ctx)
	go func() { _ = electorA.Run(ctxA) }()
	go func() { _ = electorB.Run(ctx) }()

	// Wait until A is established leader and B is standby
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if electorA.IsLeader() && !electorB.IsLeader() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !electorA.IsLeader() {
		t.Fatalf("expected elector A to be leader")
	}
	if electorB.IsLeader() {
		t.Fatalf("expected elector B to be standby")
	}

	// 1. Scan from Standby B must fail with ErrNotLeader
	_, err = scannerB.ScanOnce(ctx)
	if !errors.Is(err, ErrNotLeader) {
		t.Errorf("expected standby scanner B to return ErrNotLeader, got: %v", err)
	}

	// 2. Scan from Leader A must succeed and submit attendance
	attended, err := scannerA.ScanOnce(ctx)
	if err != nil {
		t.Fatalf("leader scan failed: %v", err)
	}
	if attended != 1 {
		t.Errorf("expected 1 attended course from leader A, got %d", attended)
	}
	if submissions.Load() != 1 {
		t.Errorf("expected exactly 1 submission, got %d", submissions.Load())
	}

	// 3. Kill Leader A and verify Standby B promotes
	cancelA()
	stopA := time.Now()

	for time.Now().Before(deadline) {
		if electorB.IsLeader() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !electorB.IsLeader() {
		t.Fatalf("expected elector B to promote to leader after A stopped")
	}
	t.Logf("elector B promoted in %v", time.Since(stopA))

	// 4. Now B is leader, B can scan
	attendedB, err := scannerB.ScanOnce(ctx)
	if err != nil {
		t.Fatalf("new leader B scan failed: %v", err)
	}
	if attendedB != 1 {
		t.Errorf("expected 1 attended from new leader B, got %d", attendedB)
	}
	if submissions.Load() != 2 {
		t.Errorf("expected 2 total submissions after failover, got %d", submissions.Load())
	}
}

func TestHATelegramExclusivity(t *testing.T) {
	var (
		pollAttemptsLeader  atomic.Int32
		pollAttemptsStandby atomic.Int32
	)

	// Mock Telegram API
	tgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/botTEST_TOKEN/getUpdates" {
			caller := r.Header.Get("X-Caller-ID")
			if caller == "leader" {
				pollAttemptsLeader.Add(1)
			} else if caller == "standby" {
				pollAttemptsStandby.Add(1)
			}
			w.Write([]byte(`{"ok":true,"result":[]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer tgServer.Close()

	client, err := NewHTTPClient()
	if err != nil {
		t.Fatal(err)
	}

	notifierA := NewTelegramNotifier(client, tgServer.URL, "TEST_TOKEN", "12345")
	notifierB := NewTelegramNotifier(client, tgServer.URL, "TEST_TOKEN", "12345")

	addrA := getFreeUDPPort(t)
	addrB := getFreeUDPPort(t)
	secret := "tg-exclusivity"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu            sync.Mutex
		pollerCancelA context.CancelFunc
		pollerCancelB context.CancelFunc
	)

	electorA := ha.NewElector(ha.ElectorConfig{
		Bind:              addrA,
		Peer:              addrB,
		Secret:            secret,
		Priority:          0,
		HeartbeatInterval: 25 * time.Millisecond,
		FailoverTimeout:   100 * time.Millisecond,
		OnPromote: func() {
			mu.Lock()
			pollerCtxA, cancel := context.WithCancel(ctx)
			pollerCancelA = cancel
			mu.Unlock()
			go notifierA.StartCommandPoller(pollerCtxA, nil)
		},
		OnDemote: func() {
			mu.Lock()
			cancel := pollerCancelA
			pollerCancelA = nil
			mu.Unlock()
			if cancel != nil {
				cancel()
			}
		},
	})

	electorB := ha.NewElector(ha.ElectorConfig{
		Bind:              addrB,
		Peer:              addrA,
		Secret:            secret,
		Priority:          1,
		HeartbeatInterval: 25 * time.Millisecond,
		FailoverTimeout:   100 * time.Millisecond,
		OnPromote: func() {
			mu.Lock()
			pollerCtxB, cancel := context.WithCancel(ctx)
			pollerCancelB = cancel
			mu.Unlock()
			go notifierB.StartCommandPoller(pollerCtxB, nil)
		},
		OnDemote: func() {
			mu.Lock()
			cancel := pollerCancelB
			pollerCancelB = nil
			mu.Unlock()
			if cancel != nil {
				cancel()
			}
		},
	})

	go func() { _ = electorA.Run(ctx) }()
	go func() { _ = electorB.Run(ctx) }()

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if electorA.IsLeader() && !electorB.IsLeader() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if !electorA.IsLeader() || electorB.IsLeader() {
		t.Fatalf("expected elector A leader and B standby")
	}

	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	cancelB := pollerCancelB
	cancelA := pollerCancelA
	mu.Unlock()

	// Standby B poller context should never have been created
	if cancelB != nil {
		t.Errorf("standby B should never have launched a command poller")
	}

	if cancelA != nil {
		cancelA()
	}
}

func TestHAElectorGoroutineLeak(t *testing.T) {
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	goroutinesStart := runtime.NumGoroutine()

	secret := "leak-test-secret"

	// Run 10 elector lifecycles
	for i := 0; i < 10; i++ {
		addrA := getFreeUDPPort(t)
		addrB := getFreeUDPPort(t)

		ctx, cancel := context.WithCancel(context.Background())
		elector := ha.NewElector(ha.ElectorConfig{
			Bind:              addrA,
			Peer:              addrB,
			Secret:            secret,
			Priority:          0,
			HeartbeatInterval: 10 * time.Millisecond,
			FailoverTimeout:   40 * time.Millisecond,
		})

		runDone := make(chan error, 1)
		go func() {
			runDone <- elector.Run(ctx)
		}()

		time.Sleep(25 * time.Millisecond)
		cancel()

		select {
		case <-runDone:
		case <-time.After(1 * time.Second):
			t.Fatalf("iteration %d: elector.Run failed to exit after cancellation", i)
		}
	}

	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	goroutinesEnd := runtime.NumGoroutine()

	if goroutinesEnd > goroutinesStart {
		t.Fatalf("goroutine leak in HA elector: start=%d, end=%d", goroutinesStart, goroutinesEnd)
	}
}
