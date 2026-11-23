// Package config loads the process configuration from the environment.
//
// There is no config file and there are no defaults for secrets: the API
// refuses to start when DATABASE_URL, REDIS_URL or WEBHOOK_SECRET are missing,
// so a half-configured deploy fails at boot instead of at the first request.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// Config is the whole runtime configuration. Nothing in this struct is read
// after startup.
type Config struct {
	Env           string
	Addr          string
	DatabaseURL   string
	RedisURL      string
	WebhookSecret string
}

// Load reads the environment once and validates it.
func Load() (Config, error) {
	cfg := Config{
		Env:           value("TALLY_ENV", "development"),
		Addr:          addr(),
		DatabaseURL:   strings.TrimSpace(os.Getenv("DATABASE_URL")),
		RedisURL:      strings.TrimSpace(os.Getenv("REDIS_URL")),
		WebhookSecret: os.Getenv("WEBHOOK_SECRET"),
	}

	if err := requireURL("DATABASE_URL", cfg.DatabaseURL, "postgres", "postgresql"); err != nil {
		return Config{}, err
	}
	if err := requireURL("REDIS_URL", cfg.RedisURL, "redis", "rediss"); err != nil {
		return Config{}, err
	}
	if cfg.WebhookSecret == "" {
		return Config{}, fmt.Errorf("WEBHOOK_SECRET is required")
	}
	if len(cfg.WebhookSecret) < 16 {
		return Config{}, fmt.Errorf("WEBHOOK_SECRET must be at least 16 characters")
	}

	return cfg, nil
}

func value(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func addr() string {
	if port := strings.TrimSpace(os.Getenv("PORT")); port != "" {
		return ":" + port
	}
	return value("ADDR", ":8080")
}

func requireURL(name, raw string, schemes ...string) error {
	if raw == "" {
		return fmt.Errorf("%s is required", name)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL: %w", name, err)
	}
	for _, scheme := range schemes {
		if u.Scheme == scheme && u.Host != "" {
			return nil
		}
	}
	return fmt.Errorf("%s must be a %s URL", name, strings.Join(schemes, " or "))
}
