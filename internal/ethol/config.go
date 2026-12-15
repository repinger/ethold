package ethol

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Username                 string
	Password                 string
	TelegramToken            string
	TelegramChatID           string
	TelegramCommandThreadID  int64
	TelegramNotifThreadID    int64
	AutoPresence             bool
	InsecureAllowExpiredCert bool
	StateRetentionDays       int
	NotifPollInterval        time.Duration
	HAPeer                   string
	HABind                   string
	HASecret                 string
	HAPriority               int
	HAHeartbeatInterval      time.Duration
	HAFailoverTimeout        time.Duration
}

// DefaultRetentionDays is the default duration for state record retention (approx 1 semester).
const DefaultRetentionDays = 90

// DefaultNotifPollInterval is the default duration between notification polling cycles.
const DefaultNotifPollInterval = 60 * time.Second

// DefaultHABind is the default local address for the HA heartbeat listener.
const DefaultHABind = ":7400"

// DefaultHAHeartbeatInterval is the default interval between HA heartbeat transmissions.
const DefaultHAHeartbeatInterval = 2 * time.Second

// DefaultHAFailoverTimeout is the default duration of missed heartbeats before failover.
const DefaultHAFailoverTimeout = 6 * time.Second

func parseBool(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes":
		return true
	default:
		return false
	}
}

func parseEnv(data []byte) map[string]string {
	env := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		env[key] = val
	}
	return env
}

func resolveValue(override, key string, fileEnv map[string]string) string {
	if override != "" {
		return override
	}
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fileEnv[key]
}

func parseInt64(s string) int64 {
	v, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return v
}

func resolveValueWithDefault(override, key string, fileEnv map[string]string, defaultVal string) string {
	if override != "" {
		return override
	}
	val := resolveValue("", key, fileEnv)
	if val == "" {
		return defaultVal
	}
	return val
}

func resolveInt(override int, key string, fileEnv map[string]string, defaultVal int, allowNegative bool) int {
	if override != 0 {
		return override
	}
	val := resolveValue("", key, fileEnv)
	if val == "" {
		return defaultVal
	}
	d, err := strconv.Atoi(strings.TrimSpace(val))
	if err != nil || (!allowNegative && d < 0) {
		return defaultVal
	}
	return d
}

func resolveInt64(override int64, key string, fileEnv map[string]string) int64 {
	if override != 0 {
		return override
	}
	if val := os.Getenv(key); val != "" {
		return parseInt64(val)
	}
	return parseInt64(fileEnv[key])
}

func resolveDuration(override time.Duration, key string, fileEnv map[string]string, defaultVal time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	val := resolveValue("", key, fileEnv)
	if val == "" {
		return defaultVal
	}
	d, err := time.ParseDuration(strings.TrimSpace(val))
	if err != nil || d <= 0 {
		return defaultVal
	}
	return d
}

func LoadConfig(path string, overrides ...Config) (*Config, error) {
	if len(overrides) > 1 {
		return nil, fmt.Errorf("at most one Config override allowed, got %d", len(overrides))
	}

	env := make(map[string]string)
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("read config file: %w", err)
		}
		if err == nil {
			env = parseEnv(data)
		}
	}

	var override Config
	if len(overrides) > 0 {
		override = overrides[0]
	}

	cfg := &Config{
		Username:                 resolveValue(override.Username, "ETHOL_EMAIL", env),
		Password:                 resolveValue(override.Password, "ETHOL_PASSWORD", env),
		TelegramToken:            resolveValue(override.TelegramToken, "TELEGRAM_TOKEN", env),
		TelegramChatID:           resolveValue(override.TelegramChatID, "TELEGRAM_CHAT_ID", env),
		TelegramCommandThreadID:  resolveInt64(override.TelegramCommandThreadID, "TELEGRAM_COMMAND_THREAD_ID", env),
		TelegramNotifThreadID:    resolveInt64(override.TelegramNotifThreadID, "TELEGRAM_NOTIF_THREAD_ID", env),
		AutoPresence:             override.AutoPresence || parseBool(resolveValue("", "ETHOL_AUTO_PRESENCE", env)),
		InsecureAllowExpiredCert: override.InsecureAllowExpiredCert || parseBool(resolveValue("", "ETHOL_INSECURE_ALLOW_EXPIRED_CERT", env)),
		StateRetentionDays:       resolveInt(override.StateRetentionDays, "ETHOL_STATE_RETENTION_DAYS", env, DefaultRetentionDays, false),
		NotifPollInterval:        resolveDuration(override.NotifPollInterval, "ETHOL_NOTIF_POLL_INTERVAL", env, DefaultNotifPollInterval),
		HAPeer:                   resolveValue(override.HAPeer, "ETHOL_HA_PEER", env),
		HABind:                   resolveValueWithDefault(override.HABind, "ETHOL_HA_BIND", env, DefaultHABind),
		HASecret:                 resolveValue(override.HASecret, "ETHOL_HA_SECRET", env),
		HAPriority:               resolveInt(override.HAPriority, "ETHOL_HA_PRIORITY", env, 0, true),
		HAHeartbeatInterval:      resolveDuration(override.HAHeartbeatInterval, "ETHOL_HA_HEARTBEAT_INTERVAL", env, DefaultHAHeartbeatInterval),
		HAFailoverTimeout:        resolveDuration(override.HAFailoverTimeout, "ETHOL_HA_FAILOVER_TIMEOUT", env, DefaultHAFailoverTimeout),
	}

	if cfg.Username == "" || cfg.Password == "" {
		return nil, errors.New("ETHOL_EMAIL and ETHOL_PASSWORD are required in config")
	}

	return cfg, nil
}
