// Package config loads the bot configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Config is the validated bot configuration.
type Config struct {
	GitLabURL      *url.URL
	GitLabToken    string
	AllowedSenders []string // normalized phone numbers, digits only
	StoreDir       string
	MaxMessageAge  time.Duration
}

const (
	defaultStoreDir      = "store"
	defaultMaxMessageAge = 5 * time.Minute
)

// Load reads and validates the configuration. getenv is usually os.Getenv.
// All problems are reported together.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{StoreDir: defaultStoreDir, MaxMessageAge: defaultMaxMessageAge}
	var errs []error

	if raw := strings.TrimSpace(getenv("GITLAB_URL")); raw == "" {
		errs = append(errs, errors.New("GITLAB_URL is required"))
	} else if u, err := parseGitLabURL(raw); err != nil {
		errs = append(errs, err)
	} else {
		cfg.GitLabURL = u
	}

	if cfg.GitLabToken = strings.TrimSpace(getenv("GITLAB_TOKEN")); cfg.GitLabToken == "" {
		errs = append(errs, errors.New("GITLAB_TOKEN is required"))
	}

	if raw := strings.TrimSpace(getenv("ALLOWED_SENDERS")); raw == "" {
		errs = append(errs, errors.New("ALLOWED_SENDERS is required"))
	} else {
		for _, entry := range strings.Split(raw, ",") {
			if strings.TrimSpace(entry) == "" {
				continue
			}
			phone, err := NormalizePhone(entry)
			if err != nil {
				errs = append(errs, fmt.Errorf("ALLOWED_SENDERS: %w", err))
				continue
			}
			cfg.AllowedSenders = append(cfg.AllowedSenders, phone)
		}
		if len(cfg.AllowedSenders) == 0 {
			errs = append(errs, errors.New("ALLOWED_SENDERS has no phone numbers"))
		}
	}

	if dir := strings.TrimSpace(getenv("STORE_DIR")); dir != "" {
		cfg.StoreDir = dir
	}

	if raw := strings.TrimSpace(getenv("MAX_MESSAGE_AGE")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 {
			errs = append(errs, fmt.Errorf("MAX_MESSAGE_AGE must be a non-negative duration such as 5m, got %q", raw))
		} else {
			cfg.MaxMessageAge = d
		}
	}

	return cfg, errors.Join(errs...)
}

func parseGitLabURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("GITLAB_URL must be an absolute URL, got %q", raw)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("GITLAB_URL must use https so the token is never sent in clear text, got %q", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("GITLAB_URL must not contain credentials, a query or a fragment")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// NormalizePhone turns "+58 412-123.4567" into "584121234567". The result is
// the international number without "+", as WhatsApp uses it in user JIDs.
func NormalizePhone(raw string) (string, error) {
	var b strings.Builder
	for i, r := range strings.TrimSpace(raw) {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0, r == ' ', r == '-', r == '.', r == '(', r == ')':
		default:
			return "", fmt.Errorf("invalid phone number %q", raw)
		}
	}
	phone := b.String()
	if len(phone) < 7 || len(phone) > 15 {
		return "", fmt.Errorf("invalid phone number %q: use the international format with country code", raw)
	}
	return phone, nil
}
