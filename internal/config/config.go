// Package config reads everything from the environment, so compose is the only config.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

type Config struct {
	DataDir string
	// Accounts is empty for a single unnamed one.
	Accounts   []string
	BaseURL    string
	WebURL     string
	Scheme     wallapop.SignScheme
	DeviceID   string
	AppVersion string

	Interval   time.Duration
	RetryEvery time.Duration
	Port       int

	MinPause  time.Duration
	MaxPause  time.Duration
	MaxPerRun int

	// Pushgateway is empty outside the Pi.
	Pushgateway string
	WarnBefore  time.Duration

	// TelegramChat is the owner's, the only chat the bot answers.
	TelegramToken string
	TelegramChat  string
	TelegramURL   string

	// Inbox watches the conversations every InboxEvery and tells what is new.
	Inbox      bool
	InboxEvery time.Duration

	LogJSON bool
}

const minInboxEvery = 20 * time.Second

func Load() (Config, error) {
	cfg := Config{
		DataDir:     env("WALLA_DATA_DIR", "./data"),
		Accounts:    list("WALLA_ACCOUNTS"),
		BaseURL:     env("WALLA_BASE_URL", wallapop.DefaultBaseURL),
		WebURL:      env("WALLA_WEB_URL", wallapop.DefaultWebURL),
		Scheme:      wallapop.SignScheme(env("WALLA_SIGN_SCHEME", string(wallapop.SchemeNone))),
		DeviceID:    env("WALLA_DEVICE_ID", ""),
		AppVersion:  env("WALLA_APP_VERSION", wallapop.DefaultAppVersion),
		Interval:    duration("WALLA_INTERVAL", 24*time.Hour),
		RetryEvery:  duration("WALLA_RETRY_EVERY", 15*time.Minute),
		Port:        number("WALLA_PORT", 8000),
		MinPause:    duration("WALLA_MIN_PAUSE", 20*time.Second),
		MaxPause:    duration("WALLA_MAX_PAUSE", 90*time.Second),
		MaxPerRun:   number("WALLA_MAX_PER_RUN", 25),
		Pushgateway: env("WALLA_PUSHGATEWAY", ""),
		WarnBefore:  duration("WALLA_WARN_BEFORE", 72*time.Hour),

		TelegramToken: env("WALLA_TELEGRAM_TOKEN", ""),
		TelegramChat:  env("WALLA_TELEGRAM_CHAT", ""),
		TelegramURL:   env("WALLA_TELEGRAM_URL", telegram.DefaultAPIURL),

		Inbox:      env("WALLA_INBOX", "on") == "on",
		InboxEvery: duration("WALLA_INBOX_EVERY", 2*time.Minute),

		LogJSON: env("WALLA_LOG_JSON", "") == "1",
	}

	// A zero wait turns the ticker into a spin loop.
	if cfg.RetryEvery < time.Minute {
		return cfg, fmt.Errorf("WALLA_RETRY_EVERY (%s) is under a minute, which would spin", cfg.RetryEvery)
	}
	if cfg.Interval < time.Minute {
		return cfg, fmt.Errorf("WALLA_INTERVAL (%s) is under a minute, which would spin", cfg.Interval)
	}
	if cfg.InboxEvery < minInboxEvery {
		return cfg, fmt.Errorf("WALLA_INBOX_EVERY (%s) is under %s, too many calls for one account", cfg.InboxEvery, minInboxEvery)
	}
	if v := env("WALLA_INBOX", "on"); v != "on" && v != "off" {
		return cfg, fmt.Errorf("WALLA_INBOX %q is not on or off", v)
	}
	if (cfg.TelegramToken == "") != (cfg.TelegramChat == "") {
		return cfg, errors.New("WALLA_TELEGRAM_TOKEN and WALLA_TELEGRAM_CHAT go together, and only one is set")
	}
	if cfg.MaxPause < cfg.MinPause {
		return cfg, fmt.Errorf("WALLA_MAX_PAUSE (%s) is below WALLA_MIN_PAUSE (%s)", cfg.MaxPause, cfg.MinPause)
	}
	if !wallapop.ValidScheme(cfg.Scheme) {
		return cfg, fmt.Errorf("WALLA_SIGN_SCHEME %q is not one of none, pipe, legacy", cfg.Scheme)
	}

	// A change on their side should be a redeploy, not a rebuild.
	if v := os.Getenv("WALLA_PATH_ITEMS"); v != "" {
		wallapop.PathItems = v
	}
	if v := os.Getenv("WALLA_PATH_REACTIVATE"); v != "" {
		wallapop.PathReactivate = v
	}
	if v := os.Getenv("WALLA_REACTIVATE_METHOD"); v != "" {
		wallapop.ReactivateMethod = v
	}

	return cfg, nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func list(key string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(key), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func number(key string, fallback int) int {
	v, err := strconv.Atoi(os.Getenv(key))
	if err != nil {
		return fallback
	}
	return v
}

func duration(key string, fallback time.Duration) time.Duration {
	v, err := time.ParseDuration(os.Getenv(key))
	if err != nil {
		return fallback
	}
	return v
}
