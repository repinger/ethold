package main

import (
	"context"
	"flag"
	"fmt"
	"html"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/repinger/ethold/internal/daemon"
	"github.com/repinger/ethold/internal/ethol"
	"github.com/repinger/ethold/internal/ha"
	"github.com/repinger/ethold/internal/telegram"
)

var version = ""

func formatVersion(tag string, isExact bool, shortSHA string) string {
	if isExact && tag != "" {
		return tag
	}
	if tag != "" {
		if shortSHA != "" {
			return tag + "-dev-" + shortSHA
		}
		return tag + "-dev"
	}
	if shortSHA != "" {
		return "dev-" + shortSHA
	}
	return "dev"
}

func detectGitInfo() (tag string, isExact bool, shortSHA string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if out, err := exec.CommandContext(ctx, "git", "describe", "--tags", "--exact-match").Output(); err == nil {
		t := strings.TrimSpace(string(out))
		if t != "" {
			return t, true, ""
		}
	}
	if out, err := exec.CommandContext(ctx, "git", "describe", "--tags", "--abbrev=0").Output(); err == nil {
		tag = strings.TrimSpace(string(out))
	}
	if out, err := exec.CommandContext(ctx, "git", "rev-parse", "--short", "HEAD").Output(); err == nil {
		shortSHA = strings.TrimSpace(string(out))
	}
	return tag, false, shortSHA
}

func detectBuildInfo() (tag string, shortSHA string) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", ""
	}
	if info.Main.Version != "" && info.Main.Version != "(devel)" && !strings.Contains(info.Main.Version, "-") {
		tag = info.Main.Version
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			shortSHA = s.Value[:7]
			break
		}
	}
	return tag, shortSHA
}

func getVersion() string {
	if version != "" {
		return version
	}
	tag, isExact, sha := detectGitInfo()
	if tag != "" || sha != "" {
		return formatVersion(tag, isExact, sha)
	}
	if t, sha := detectBuildInfo(); t != "" || sha != "" {
		return formatVersion(t, t != "", sha)
	}
	return "dev"
}

// ponytail: fixed backoff params (5s base, 2m cap). upgrade path: make configurable via env if needed.
func loginWithBackoff(ctx context.Context, auth *ethol.AuthManager, phase string) bool {
	delay := 5 * time.Second
	const maxDelay = 2 * time.Minute
	for attempt := 1; ; attempt++ {
		if _, err := auth.Login(ctx); err == nil {
			return true
		} else {
			slog.Error("CAS SSO login failed, retrying", "phase", phase, "error", err, "attempt", attempt, "retry_in", delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		delay *= 2
		if delay > maxDelay {
			delay = maxDelay
		}
	}
}

func startNotificationPoller(
	ctx context.Context,
	academic *ethol.AcademicManager,
	auth *ethol.AuthManager,
	notifier *telegram.Notifier,
	interval time.Duration,
) {
	academic.StartNotificationPoller(ctx, interval, auth.EnsureSession, nil, func(ket string) {
		title := "NOTIFIKASI TUGAS BARU"
		upperKet := strings.ToUpper(ket)
		if strings.Contains(upperKet, "PENGINGAT") || strings.Contains(upperKet, "REMINDER") {
			title = "PENGINGAT TUGAS"
		}
		_ = notifier.SendMessage(ctx, fmt.Sprintf("📝 <b>%s:</b>\n%s", title, html.EscapeString(ket)))
	}, func(kode, ket string) {
		title := "NOTIFIKASI ETHOL"
		if k := strings.TrimSpace(kode); k != "" {
			title = fmt.Sprintf("NOTIFIKASI %s", html.EscapeString(k))
		}
		_ = notifier.SendMessage(ctx, fmt.Sprintf("🔔 <b>%s:</b>\n%s", title, html.EscapeString(ket)))
	})
}

func applyZeroOverrides(cfg *ethol.Config, setFlags map[string]bool, haPriority, stateRetentionDays int) {
	if setFlags["ha-priority"] {
		cfg.HAPriority = haPriority
	}
	if setFlags["state-retention-days"] && stateRetentionDays >= 0 {
		cfg.StateRetentionDays = stateRetentionDays
	}
}

func main() {
	if err := run(); err != nil {
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", ".env", "Path to .env config file")
	statePath := flag.String("state", "attended_keys.json", "Path to state file")
	once := flag.Bool("once", false, "Run single scan pass and exit")
	concurrency := flag.Int("concurrency", 4, "Concurrent workers for course checking")
	showVersion := flag.Bool("version", false, "Print program version and exit")
	username := flag.String("username", "", "ETHOL CAS username or NRP")
	password := flag.String("password", "", "ETHOL CAS password")
	telegramToken := flag.String("telegram-token", "", "Telegram bot token")
	telegramChatID := flag.String("telegram-chat-id", "", "Telegram chat ID")
	telegramCommandThreadID := flag.Int64("telegram-command-thread-id", 0, "Telegram command topic thread ID (forum supergroups)")
	telegramNotifThreadID := flag.Int64("telegram-notif-thread-id", 0, "Telegram notification topic thread ID (forum supergroups)")
	stateRetentionDays := flag.Int("state-retention-days", 0, "Days to retain presence state records (0 to use config default)")
	notifPollInterval := flag.Duration("notif-poll-interval", 0, "Notification poll interval (e.g. 60s, 2m; 0 uses config default)")
	insecureAllowExpiredCert := flag.Bool("insecure-allow-expired-cert", false, "Allow expired HTTPS certificates for *.pens.ac.id")
	haPeer := flag.String("ha-peer", "", "Peer address host:port for heartbeat exchange")
	haBind := flag.String("ha-bind", "", "Local bind address for heartbeat listener (default :7400)")
	haSecret := flag.String("ha-secret", "", "Shared secret for heartbeat authentication")
	haPriority := flag.Int("ha-priority", 0, "Election priority (lower wins)")
	haHeartbeatInterval := flag.Duration("ha-heartbeat-interval", 0, "Heartbeat send interval (0 uses config default)")
	haFailoverTimeout := flag.Duration("ha-failover-timeout", 0, "Failover timeout duration before promotion (0 uses config default)")
	flag.Parse()

	if *showVersion {
		fmt.Printf("Version %s\n", getVersion())
		return nil
	}

	initDevPprof()
	logLevel := ethol.DefaultLogLevel()
	slog.SetDefault(slog.New(ethol.NewPrettyHandler(os.Stdout, &ethol.PrettyHandlerOptions{Level: logLevel})))
	slog.Info("Starting ethold", "version", getVersion())

	setFlags := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		setFlags[f.Name] = true
	})

	cfg, err := ethol.LoadConfig(*configPath, ethol.Config{
		Username:                 *username,
		Password:                 *password,
		TelegramToken:            *telegramToken,
		TelegramChatID:           *telegramChatID,
		TelegramCommandThreadID:  *telegramCommandThreadID,
		TelegramNotifThreadID:    *telegramNotifThreadID,
		InsecureAllowExpiredCert: *insecureAllowExpiredCert,
		NotifPollInterval:        *notifPollInterval,
		HAPeer:                   *haPeer,
		HABind:                   *haBind,
		HASecret:                 *haSecret,
		HAPriority:               *haPriority,
		HAHeartbeatInterval:      *haHeartbeatInterval,
		HAFailoverTimeout:        *haFailoverTimeout,
	})
	if err != nil {
		slog.Error("Failed to load configuration", "path", *configPath, "error", err)
		return err
	}
	applyZeroOverrides(cfg, setFlags, *haPriority, *stateRetentionDays)

	client, err := ethol.NewHTTPClient(ethol.ClientConfig{
		InsecureAllowExpiredCert: cfg.InsecureAllowExpiredCert,
	})
	if err != nil {
		slog.Error("Failed to create HTTP client", "error", err)
		return err
	}
	if cfg.InsecureAllowExpiredCert {
		slog.Warn("insecure expired certificate bypass enabled for pens.ac.id")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	baseURL := "https://ethol.pens.ac.id"
	auth := ethol.NewAuthManager(client, baseURL, cfg.Username, cfg.Password)
	courses := ethol.NewCourseManager(client, baseURL, 10*time.Minute)
	academic := ethol.NewAcademicManager(client, baseURL, 10*time.Minute)
	notifier := telegram.NewNotifier(client, "", cfg.TelegramToken, cfg.TelegramChatID)
	notifier.SetThreadIDs(cfg.TelegramCommandThreadID, cfg.TelegramNotifThreadID)

	var (
		state    *daemon.StateManager
		presence *ethol.PresenceEngine
	)
	if cfg.AutoPresence {
		state, err = daemon.NewStateManager(*statePath, cfg.StateRetentionDays)
		if err != nil {
			slog.Error("Failed to initialize state manager", "path", *statePath, "error", err)
			return err
		}
		presence = ethol.NewPresenceEngine(client, baseURL)
	} else {
		slog.Info("Auto-presence disabled, running in academic-only mode")
	}

	scanner := daemon.NewScanner(auth, courses, presence, academic, state, notifier, *concurrency)

	if cfg.TelegramToken != "" && cfg.TelegramChatID != "" {
		if cfg.AutoPresence {
			notifier.SetInlineKeyboard([][]telegram.InlineButton{
				{{Text: "📅 Jadwal", Data: "/jadwal"}, {Text: "📝 Tugas", Data: "/tugas"}},
				{{Text: "👥 Presensi Kelas", Data: "/presensi_kelas"}, {Text: "📊 Rekap", Data: "/rekap"}},
				{{Text: "⚡ Scan Presensi", Data: "/check"}, {Text: "📌 Hari Ini", Data: "/today"}},
				{{Text: "ℹ️ Status", Data: "/status"}, {Text: "❓ Bantuan", Data: "/help"}},
			})
		} else {
			notifier.SetInlineKeyboard([][]telegram.InlineButton{
				{{Text: "📅 Jadwal", Data: "/jadwal"}, {Text: "📝 Tugas", Data: "/tugas"}},
				{{Text: "🎓 Ujian", Data: "/ujian"}, {Text: "📊 Rekap", Data: "/rekap"}},
				{{Text: "📚 Materi", Data: "/materi"}, {Text: "📢 Pengumuman", Data: "/pengumuman"}},
				{{Text: "ℹ️ Status", Data: "/status"}, {Text: "❓ Bantuan", Data: "/help"}},
			})
		}
	}

	// High availability active-standby coordinator
	if cfg.HAPeer != "" {
		type haTerm struct {
			cancel context.CancelFunc
			wg     sync.WaitGroup
		}
		var (
			termMu     sync.Mutex
			activeTerm *haTerm
		)

		onPromote := func() {
			termMu.Lock()
			prev := activeTerm
			if prev != nil {
				prev.cancel()
			}
			termCtx, cancel := context.WithCancel(ctx)
			cur := &haTerm{cancel: cancel}
			activeTerm = cur
			termMu.Unlock()

			go func(prevTerm, curTerm *haTerm, tCtx context.Context) {
				slog.Info("HA: promoting instance to leader")
				if !loginWithBackoff(tCtx, auth, "ha_promotion") {
					return
				}
				slog.Info("HA: CAS SSO login succeeded on promotion")

				if prevTerm != nil {
					prevTerm.wg.Wait()
				}
				if tCtx.Err() != nil {
					return
				}

				if state != nil {
					if reloadErr := state.Reload(); reloadErr != nil {
						slog.Warn("HA: failed to reload state file from disk", "error", reloadErr)
					} else {
						slog.Info("HA: reloaded state file on promotion", "count", state.Count())
					}
				}

				activated := func() bool {
					termMu.Lock()
					defer termMu.Unlock()
					if tCtx.Err() != nil {
						return false
					}
					if cfg.TelegramToken != "" && cfg.TelegramChatID != "" {
						curTerm.wg.Add(2)
						go func() {
							defer curTerm.wg.Done()
							notifier.StartCommandPoller(tCtx, scanner.HandleTelegramCommand)
						}()
						go func() {
							defer curTerm.wg.Done()
							startNotificationPoller(tCtx, academic, auth, notifier, cfg.NotifPollInterval)
						}()
						go func() {
							if err := scanner.NotifyStartup(tCtx, getVersion()); err != nil {
								slog.Warn("Failed to send Telegram startup notification on promotion", "error", err)
							}
						}()
					}
					scanner.SetPaused(false)
					return true
				}()
				if !activated {
					return
				}
				slog.Info("HA: promotion complete, scanner unpaused")
			}(prev, cur, termCtx)
		}

		onDemote := func() {
			termMu.Lock()
			if activeTerm != nil {
				activeTerm.cancel()
			}
			termMu.Unlock()

			scanner.SetPaused(true)
			slog.Info("HA: demoted to standby, scanner paused and pollers stopped")
		}

		elector := ha.NewElector(ha.ElectorConfig{
			Peer:              cfg.HAPeer,
			Bind:              cfg.HABind,
			Secret:            cfg.HASecret,
			Priority:          cfg.HAPriority,
			HeartbeatInterval: cfg.HAHeartbeatInterval,
			FailoverTimeout:   cfg.HAFailoverTimeout,
			StateHashFunc: func() uint64 {
				if state != nil {
					return state.Hash()
				}
				return 0
			},
			OnPromote: onPromote,
			OnDemote:  onDemote,
		})

		scanner.SetLeaderGate(func() bool {
			return elector.IsLeader()
		})
		scanner.SetHAStatusProvider(func() *telegram.HAStartupInfo {
			st := elector.Status()
			var age time.Duration
			if !st.LastPeerHeartbeat.IsZero() {
				age = time.Since(st.LastPeerHeartbeat).Truncate(time.Second)
			}
			return &telegram.HAStartupInfo{
				Enabled:          true,
				Role:             st.Role.String(),
				Priority:         st.Priority,
				Peer:             st.Peer,
				PeerActive:       st.PeerActive,
				PeerRole:         st.PeerRole.String(),
				PeerPriority:     st.PeerPriority,
				LastHeartbeatAge: age,
				LocalStateHash:   st.LocalStateHash,
				PeerStateHash:    st.PeerStateHash,
				StateSynced:      st.StateSynced,
			}
		})
		scanner.SetPaused(true)

		go func() {
			if runErr := elector.Run(ctx); runErr != nil && ctx.Err() == nil {
				slog.Error("HA elector error", "error", runErr)
			}
		}()
	} else {
		authReady := make(chan struct{})
		scanner.SetAuthReady(authReady)

		go func() {
			if loginWithBackoff(ctx, auth, "startup") {
				close(authReady)
			}
		}()

		if cfg.TelegramToken != "" && cfg.TelegramChatID != "" {
			go notifier.StartCommandPoller(ctx, scanner.HandleTelegramCommand)
			go func() {
				select {
				case <-ctx.Done():
					return
				case <-authReady:
				}
				startNotificationPoller(ctx, academic, auth, notifier, cfg.NotifPollInterval)
			}()

			go func() {
				if err := scanner.NotifyStarting(ctx, getVersion()); err != nil {
					slog.Warn("Failed to send Telegram starting notification", "error", err)
				}
				select {
				case <-ctx.Done():
					return
				case <-authReady:
				}
				if err := scanner.NotifyStartup(ctx, getVersion()); err != nil {
					slog.Warn("Failed to send Telegram startup notification", "error", err)
				}
			}()
		}
	}

	if *once {
		if !cfg.AutoPresence {
			slog.Info("Auto-presence is disabled, nothing to scan")
			return nil
		}
		slog.Info("Running in single-pass scan mode")
		attended, err := scanner.ScanOnce(ctx)
		if err != nil {
			slog.Error("Scan failed", "error", err)
			return err
		}
		slog.Info("Scan completed", "attended", attended)
		return nil
	}

	if !cfg.AutoPresence {
		slog.Info("Academic daemon running (auto-presence disabled)")
		<-ctx.Done()
		slog.Info("Daemon stopped")
		return nil
	}

	slog.Info("Starting auto-presence daemon", "concurrency", *concurrency)
	if err := scanner.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Daemon stopped with error: %v\n", err)
		return err
	}
	return nil
}
