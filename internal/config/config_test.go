package config

import (
	"strings"
	"testing"
	"time"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestLoadValidConfiguration(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"GITLAB_URL":      "https://gitlab.example.com/",
		"GITLAB_TOKEN":    " glpat-abc ",
		"ALLOWED_SENDERS": "+58 412-123.4567, 34600111222,",
		"STORE_DIR":       "/data",
		"MAX_MESSAGE_AGE": "90s",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := cfg.GitLabURL.String(); got != "https://gitlab.example.com" {
		t.Errorf("GitLabURL = %q", got)
	}
	if cfg.GitLabToken != "glpat-abc" {
		t.Errorf("GitLabToken = %q", cfg.GitLabToken)
	}
	if got := strings.Join(cfg.AllowedSenders, ","); got != "584121234567,34600111222" {
		t.Errorf("AllowedSenders = %q", got)
	}
	if cfg.StoreDir != "/data" {
		t.Errorf("StoreDir = %q", cfg.StoreDir)
	}
	if cfg.MaxMessageAge != 90*time.Second {
		t.Errorf("MaxMessageAge = %v", cfg.MaxMessageAge)
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"GITLAB_URL":      "https://gitlab.example.com",
		"GITLAB_TOKEN":    "t",
		"ALLOWED_SENDERS": "584121234567",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.StoreDir != "store" || cfg.MaxMessageAge != 5*time.Minute {
		t.Fatalf("defaults = %q, %v", cfg.StoreDir, cfg.MaxMessageAge)
	}
}

func TestLoadRejectsInvalidConfiguration(t *testing.T) {
	valid := map[string]string{
		"GITLAB_URL":      "https://gitlab.example.com",
		"GITLAB_TOKEN":    "t",
		"ALLOWED_SENDERS": "584121234567",
	}

	tests := []struct {
		name     string
		override map[string]string
		wantErr  string
	}{
		{name: "missing url", override: map[string]string{"GITLAB_URL": ""}, wantErr: "GITLAB_URL is required"},
		{name: "http url", override: map[string]string{"GITLAB_URL": "http://gitlab.example.com"}, wantErr: "must use https"},
		{name: "relative url", override: map[string]string{"GITLAB_URL": "gitlab.example.com"}, wantErr: "absolute URL"},
		{name: "url with credentials", override: map[string]string{"GITLAB_URL": "https://u:p@gitlab.example.com"}, wantErr: "must not contain credentials"},
		{name: "missing token", override: map[string]string{"GITLAB_TOKEN": " "}, wantErr: "GITLAB_TOKEN is required"},
		{name: "missing senders", override: map[string]string{"ALLOWED_SENDERS": ""}, wantErr: "ALLOWED_SENDERS is required"},
		{name: "only separators", override: map[string]string{"ALLOWED_SENDERS": " , "}, wantErr: "no phone numbers"},
		{name: "phone with letters", override: map[string]string{"ALLOWED_SENDERS": "58412abc"}, wantErr: "invalid phone number"},
		{name: "phone too short", override: map[string]string{"ALLOWED_SENDERS": "123"}, wantErr: "international format"},
		{name: "bad duration", override: map[string]string{"MAX_MESSAGE_AGE": "soon"}, wantErr: "MAX_MESSAGE_AGE"},
		{name: "negative duration", override: map[string]string{"MAX_MESSAGE_AGE": "-1m"}, wantErr: "MAX_MESSAGE_AGE"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := map[string]string{}
			for k, v := range valid {
				values[k] = v
			}
			for k, v := range tt.override {
				values[k] = v
			}

			_, err := Load(env(values))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	_, err := Load(env(map[string]string{}))
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"GITLAB_URL", "GITLAB_TOKEN", "ALLOWED_SENDERS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}
