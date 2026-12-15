package ethol

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadEnvConfig(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")

	content := `
# Comment line
ETHOL_EMAIL=user@student.pens.ac.id
ETHOL_PASSWORD="secret_password"
TELEGRAM_TOKEN='123456:ABC-DEF'
export TELEGRAM_CHAT_ID=987654321
TELEGRAM_COMMAND_THREAD_ID=101
TELEGRAM_NOTIF_THREAD_ID=202
`
	if err := os.WriteFile(envPath, []byte(content), 0600); err != nil {
		t.Fatalf("write temp env: %v", err)
	}

	cfg, err := LoadConfig(envPath)
	if err != nil {
		t.Fatalf("LoadConfig returned unexpected error: %v", err)
	}

	if cfg.Username != "user@student.pens.ac.id" {
		t.Errorf("expected username 'user@student.pens.ac.id', got '%s'", cfg.Username)
	}
	if cfg.Password != "secret_password" {
		t.Errorf("expected password 'secret_password', got '%s'", cfg.Password)
	}
	if cfg.TelegramToken != "123456:ABC-DEF" {
		t.Errorf("expected telegram_token '123456:ABC-DEF', got '%s'", cfg.TelegramToken)
	}
	if cfg.TelegramChatID != "987654321" {
		t.Errorf("expected telegram_chat_id '987654321', got '%s'", cfg.TelegramChatID)
	}
	if cfg.TelegramCommandThreadID != 101 {
		t.Errorf("expected telegram_command_thread_id 101, got %d", cfg.TelegramCommandThreadID)
	}
	if cfg.TelegramNotifThreadID != 202 {
		t.Errorf("expected telegram_notif_thread_id 202, got %d", cfg.TelegramNotifThreadID)
	}
}

func TestLoadEnvConfigValidation(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")

	if err := os.WriteFile(envPath, []byte("TELEGRAM_TOKEN=123\n"), 0600); err != nil {
		t.Fatalf("write temp env: %v", err)
	}

	_, err := LoadConfig(envPath)
	if err == nil {
		t.Fatal("expected error for missing credentials, got nil")
	}
}

func TestLoadConfigFromEnv(t *testing.T) {
	t.Setenv("ETHOL_EMAIL", "env_user@student.pens.ac.id")
	t.Setenv("ETHOL_PASSWORD", "env_secret")
	t.Setenv("TELEGRAM_TOKEN", "env_token")
	t.Setenv("TELEGRAM_CHAT_ID", "112233")

	// Missing .env file should not fail if env vars provide required credentials
	cfg, err := LoadConfig("nonexistent.env")
	if err != nil {
		t.Fatalf("unexpected error when loading from env: %v", err)
	}

	if cfg.Username != "env_user@student.pens.ac.id" {
		t.Errorf("expected username 'env_user@student.pens.ac.id', got '%s'", cfg.Username)
	}
	if cfg.Password != "env_secret" {
		t.Errorf("expected password 'env_secret', got '%s'", cfg.Password)
	}
	if cfg.TelegramToken != "env_token" {
		t.Errorf("expected token 'env_token', got '%s'", cfg.TelegramToken)
	}
	if cfg.TelegramChatID != "112233" {
		t.Errorf("expected chat id '112233', got '%s'", cfg.TelegramChatID)
	}
}

func TestLoadConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	content := `
ETHOL_EMAIL=file_user
ETHOL_PASSWORD=file_pass
TELEGRAM_TOKEN=file_token
TELEGRAM_CHAT_ID=file_chat
`
	if err := os.WriteFile(envPath, []byte(content), 0600); err != nil {
		t.Fatalf("write temp env: %v", err)
	}

	// Env overrides file
	t.Setenv("ETHOL_PASSWORD", "env_pass")
	t.Setenv("TELEGRAM_TOKEN", "env_token")
	t.Setenv("TELEGRAM_NOTIF_THREAD_ID", "333")

	// Flag override overrides env and file
	flagOverride := Config{
		Username:                "flag_user",
		TelegramCommandThreadID: 444,
	}

	cfg, err := LoadConfig(envPath, flagOverride)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Username != "flag_user" {
		t.Errorf("expected username 'flag_user' (flag override), got '%s'", cfg.Username)
	}
	if cfg.Password != "env_pass" {
		t.Errorf("expected password 'env_pass' (env override), got '%s'", cfg.Password)
	}
	if cfg.TelegramToken != "env_token" {
		t.Errorf("expected token 'env_token' (env override), got '%s'", cfg.TelegramToken)
	}
	if cfg.TelegramChatID != "file_chat" {
		t.Errorf("expected chat id 'file_chat' (file fallback), got '%s'", cfg.TelegramChatID)
	}
	if cfg.TelegramCommandThreadID != 444 {
		t.Errorf("expected command thread 444, got %d", cfg.TelegramCommandThreadID)
	}
	if cfg.TelegramNotifThreadID != 333 {
		t.Errorf("expected notif thread 333, got %d", cfg.TelegramNotifThreadID)
	}
}

func TestLoadConfigAutoPresence(t *testing.T) {
	cases := []struct {
		envVal   string
		expected bool
	}{
		{"", false},
		{"false", false},
		{"0", false},
		{"no", false},
		{"true", true},
		{"TRUE", true},
		{"1", true},
		{"yes", true},
		{"YES", true},
	}

	for _, tc := range cases {
		t.Run(tc.envVal, func(t *testing.T) {
			t.Setenv("ETHOL_EMAIL", "dummy_user")
			t.Setenv("ETHOL_PASSWORD", "dummy_pass")
			t.Setenv("ETHOL_AUTO_PRESENCE", tc.envVal)

			cfg, err := LoadConfig("")
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			if cfg.AutoPresence != tc.expected {
				t.Errorf("ETHOL_AUTO_PRESENCE=%q: expected %v, got %v", tc.envVal, tc.expected, cfg.AutoPresence)
			}
		})
	}
}

func TestLoadConfigInsecureAllowExpiredCert(t *testing.T) {
	cases := []struct {
		name     string
		envVal   string
		override bool
		expected bool
	}{
		{"default false", "", false, false},
		{"false string", "false", false, false},
		{"zero string", "0", false, false},
		{"true string", "true", false, true},
		{"one string", "1", false, true},
		{"yes string", "yes", false, true},
		{"flag override takes precedence", "false", true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ETHOL_EMAIL", "dummy_user")
			t.Setenv("ETHOL_PASSWORD", "dummy_pass")
			t.Setenv("ETHOL_INSECURE_ALLOW_EXPIRED_CERT", tc.envVal)

			cfg, err := LoadConfig("", Config{InsecureAllowExpiredCert: tc.override})
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			if cfg.InsecureAllowExpiredCert != tc.expected {
				t.Errorf("expected %v, got %v", tc.expected, cfg.InsecureAllowExpiredCert)
			}
		})
	}
}

func TestLoadConfigNotifPollInterval(t *testing.T) {
	cases := []struct {
		name     string
		envVal   string
		override time.Duration
		expected time.Duration
	}{
		{"default on empty", "", 0, DefaultNotifPollInterval},
		{"custom duration 30s", "30s", 0, 30 * time.Second},
		{"custom duration 2m", "2m", 0, 2 * time.Minute},
		{"fallback on invalid string", "not-a-duration", 0, DefaultNotifPollInterval},
		{"fallback on negative duration", "-5s", 0, DefaultNotifPollInterval},
		{"fallback on zero duration string", "0s", 0, DefaultNotifPollInterval},
		{"flag override takes precedence", "30s", 90 * time.Second, 90 * time.Second},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ETHOL_EMAIL", "dummy_user")
			t.Setenv("ETHOL_PASSWORD", "dummy_pass")
			if tc.envVal != "" {
				t.Setenv("ETHOL_NOTIF_POLL_INTERVAL", tc.envVal)
			} else {
				t.Setenv("ETHOL_NOTIF_POLL_INTERVAL", "")
			}

			var override Config
			if tc.override > 0 {
				override.NotifPollInterval = tc.override
			}

			cfg, err := LoadConfig("", override)
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			if cfg.NotifPollInterval != tc.expected {
				t.Errorf("expected %v, got %v", tc.expected, cfg.NotifPollInterval)
			}
		})
	}
}

func TestLoadConfigHA(t *testing.T) {
	t.Run("defaults when HA is not configured", func(t *testing.T) {
		t.Setenv("ETHOL_EMAIL", "dummy")
		t.Setenv("ETHOL_PASSWORD", "dummy")
		cfg, err := LoadConfig("")
		if err != nil {
			t.Fatalf("LoadConfig unexpected error: %v", err)
		}
		if cfg.HAPeer != "" {
			t.Errorf("expected empty HAPeer, got %s", cfg.HAPeer)
		}
		if cfg.HABind != DefaultHABind {
			t.Errorf("expected default HABind %s, got %s", DefaultHABind, cfg.HABind)
		}
		if cfg.HAHeartbeatInterval != DefaultHAHeartbeatInterval {
			t.Errorf("expected default HAHeartbeatInterval %v, got %v", DefaultHAHeartbeatInterval, cfg.HAHeartbeatInterval)
		}
		if cfg.HAFailoverTimeout != DefaultHAFailoverTimeout {
			t.Errorf("expected default HAFailoverTimeout %v, got %v", DefaultHAFailoverTimeout, cfg.HAFailoverTimeout)
		}
		if cfg.HAPriority != 0 {
			t.Errorf("expected default HAPriority 0, got %d", cfg.HAPriority)
		}
	})

	t.Run("loaded from env", func(t *testing.T) {
		t.Setenv("ETHOL_EMAIL", "dummy")
		t.Setenv("ETHOL_PASSWORD", "dummy")
		t.Setenv("ETHOL_HA_PEER", "192.168.1.2:7400")
		t.Setenv("ETHOL_HA_BIND", ":7401")
		t.Setenv("ETHOL_HA_SECRET", "my-secret")
		t.Setenv("ETHOL_HA_PRIORITY", "2")
		t.Setenv("ETHOL_HA_HEARTBEAT_INTERVAL", "1s")
		t.Setenv("ETHOL_HA_FAILOVER_TIMEOUT", "4s")

		cfg, err := LoadConfig("")
		if err != nil {
			t.Fatalf("LoadConfig unexpected error: %v", err)
		}
		if cfg.HAPeer != "192.168.1.2:7400" {
			t.Errorf("expected HAPeer '192.168.1.2:7400', got %s", cfg.HAPeer)
		}
		if cfg.HABind != ":7401" {
			t.Errorf("expected HABind ':7401', got %s", cfg.HABind)
		}
		if cfg.HASecret != "my-secret" {
			t.Errorf("expected HASecret 'my-secret', got %s", cfg.HASecret)
		}
		if cfg.HAPriority != 2 {
			t.Errorf("expected HAPriority 2, got %d", cfg.HAPriority)
		}
		if cfg.HAHeartbeatInterval != 1*time.Second {
			t.Errorf("expected HAHeartbeatInterval 1s, got %v", cfg.HAHeartbeatInterval)
		}
		if cfg.HAFailoverTimeout != 4*time.Second {
			t.Errorf("expected HAFailoverTimeout 4s, got %v", cfg.HAFailoverTimeout)
		}
	})

	t.Run("overridden by struct override", func(t *testing.T) {
		t.Setenv("ETHOL_EMAIL", "dummy")
		t.Setenv("ETHOL_PASSWORD", "dummy")
		t.Setenv("ETHOL_HA_PEER", "192.168.1.2:7400")

		cfg, err := LoadConfig("", Config{
			HAPeer:              "10.0.0.1:7400",
			HABind:              ":8888",
			HASecret:            "override-secret",
			HAPriority:          5,
			HAHeartbeatInterval: 3 * time.Second,
			HAFailoverTimeout:   10 * time.Second,
		})
		if err != nil {
			t.Fatalf("LoadConfig unexpected error: %v", err)
		}
		if cfg.HAPeer != "10.0.0.1:7400" {
			t.Errorf("expected override HAPeer '10.0.0.1:7400', got %s", cfg.HAPeer)
		}
		if cfg.HABind != ":8888" {
			t.Errorf("expected override HABind ':8888', got %s", cfg.HABind)
		}
		if cfg.HASecret != "override-secret" {
			t.Errorf("expected override HASecret 'override-secret', got %s", cfg.HASecret)
		}
		if cfg.HAPriority != 5 {
			t.Errorf("expected override HAPriority 5, got %d", cfg.HAPriority)
		}
		if cfg.HAHeartbeatInterval != 3*time.Second {
			t.Errorf("expected override HAHeartbeatInterval 3s, got %v", cfg.HAHeartbeatInterval)
		}
		if cfg.HAFailoverTimeout != 10*time.Second {
			t.Errorf("expected override HAFailoverTimeout 10s, got %v", cfg.HAFailoverTimeout)
		}
	})
	t.Run("negative HA priority allowed while negative retention uses default", func(t *testing.T) {
		t.Setenv("ETHOL_EMAIL", "dummy")
		t.Setenv("ETHOL_PASSWORD", "dummy")
		t.Setenv("ETHOL_HA_PRIORITY", "-5")
		t.Setenv("ETHOL_STATE_RETENTION_DAYS", "-1")

		cfg, err := LoadConfig("")
		if err != nil {
			t.Fatalf("LoadConfig unexpected error: %v", err)
		}
		if cfg.HAPriority != -5 {
			t.Errorf("expected HAPriority -5, got %d", cfg.HAPriority)
		}
		if cfg.StateRetentionDays != DefaultRetentionDays {
			t.Errorf("expected default StateRetentionDays %d, got %d", DefaultRetentionDays, cfg.StateRetentionDays)
		}
	})
}

func TestLoadConfig_TooManyOverrides(t *testing.T) {
	_, err := LoadConfig("", Config{}, Config{})
	if err == nil {
		t.Fatal("expected error with multiple Config overrides, got nil")
	}
}

func BenchmarkParseEnv(b *testing.B) {
	// ponytail: static 15-line env fixture, add file loader benchmark when env size grows
	raw := []byte(`# Configuration for ethold
ETHOL_EMAIL=3120600001
ETHOL_PASSWORD="secret_password_here"
ETHOL_BASE_URL='https://ethol.pens.ac.id'
ETHOL_CAS_URL=https://cas.pens.ac.id/cas

# Notification
ETHOL_TELEGRAM_BOT_TOKEN=123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11
ETHOL_TELEGRAM_CHAT_ID="999888777"

# Intervals
ETHOL_POLL_INTERVAL=60s
ETHOL_AUTO_PRESENCE=true
export ETHOL_DEBUG=1
`)
	b.ResetTimer()
	for b.Loop() {
		_ = parseEnv(raw)
	}
}
