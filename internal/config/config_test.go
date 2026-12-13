package config

import (
	"strings"
	"testing"
	"time"
)

func envMap(m map[string]string) LookupFunc {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func validEnv() map[string]string {
	return map[string]string{
		"DATABASE_URL":   "postgres://u:p@localhost:5432/receiptiq?sslmode=disable",
		"SESSION_SECRET": strings.Repeat("s", 32),
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := LoadFrom(envMap(validEnv()))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.App.Env != EnvDevelopment || cfg.App.Port != 8080 || cfg.App.IsProduction() {
		t.Errorf("app defaults: %+v", cfg.App)
	}
	if cfg.Session.Duration != 7*24*time.Hour || cfg.Session.CookieName != "receiptiq_session" {
		t.Errorf("session defaults: %+v", cfg.Session)
	}
	if cfg.Storage.ReceiptPath != "./data/receipts" || cfg.Storage.MaxUploadBytes != 15<<20 {
		t.Errorf("storage defaults: %+v", cfg.Storage)
	}
	if cfg.OCR.Language != "eng" || cfg.OCR.TesseractPath != "" || cfg.OCR.Timeout != time.Minute ||
		cfg.Processing.MaxRetries != 3 {
		t.Errorf("ocr/processing defaults: %+v %+v", cfg.OCR, cfg.Processing)
	}
	if cfg.Processing.Workers != 2 || cfg.Processing.Timeout != 5*time.Minute ||
		cfg.Processing.PollInterval != 10*time.Second {
		t.Errorf("processing defaults: %+v", cfg.Processing)
	}
}

func TestProcessingSettingsValidated(t *testing.T) {
	cases := map[string]map[string]string{
		"PROCESSING_WORKERS":       {"PROCESSING_WORKERS": "0"},
		"MAX_PROCESSING_RETRIES":   {"MAX_PROCESSING_RETRIES": "-1"},
		"PROCESSING_TIMEOUT":       {"PROCESSING_TIMEOUT": "1s"},
		"PROCESSING_POLL_INTERVAL": {"PROCESSING_POLL_INTERVAL": "10ms"},
		"OCR_TIMEOUT":              {"OCR_TIMEOUT": "10m", "PROCESSING_TIMEOUT": "5m"},
	}
	for want, extra := range cases {
		env := validEnv()
		for k, v := range extra {
			env[k] = v
		}
		_, err := LoadFrom(envMap(env))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: error %v should mention %s", extra, err, want)
		}
	}
}

func TestOCRLanguageAcceptsCombinations(t *testing.T) {
	env := validEnv()
	env["OCR_LANGUAGE"] = "eng+swa"
	if _, err := LoadFrom(envMap(env)); err != nil {
		t.Errorf("eng+swa should be valid: %v", err)
	}
}

func TestOpenAIKeyNotRequiredYet(t *testing.T) {
	if _, err := LoadFrom(envMap(validEnv())); err != nil {
		t.Fatalf("Phase 1 must start without OpenAI credentials: %v", err)
	}
}

func TestLoadMissingRequired(t *testing.T) {
	_, err := LoadFrom(envMap(map[string]string{}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, key := range []string{"DATABASE_URL", "SESSION_SECRET"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error does not mention %s: %v", key, err)
		}
	}
}

func TestLoadInvalidValues(t *testing.T) {
	env := validEnv()
	env["SESSION_SECRET"] = "short"
	env["APP_PORT"] = "abc"
	env["SESSION_DURATION"] = "forever"
	env["APP_ENV"] = "staging"
	env["DATABASE_URL"] = "mysql://x"
	env["MAX_PROCESSING_RETRIES"] = "-1"
	env["MAX_UPLOAD_SIZE_MB"] = "0"
	env["OCR_LANGUAGE"] = "eng; rm -rf /"

	_, err := LoadFrom(envMap(env))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"SESSION_SECRET", "APP_PORT", "SESSION_DURATION", "APP_ENV", "DATABASE_URL", "MAX_PROCESSING_RETRIES", "MAX_UPLOAD_SIZE_MB", "OCR_LANGUAGE"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}

func TestRejectsExampleSecret(t *testing.T) {
	env := validEnv()
	env["SESSION_SECRET"] = placeholderSecret
	if _, err := LoadFrom(envMap(env)); err == nil || !strings.Contains(err.Error(), "example value") {
		t.Errorf("expected placeholder secret to be rejected, got %v", err)
	}
}

func TestParseEnvLine(t *testing.T) {
	cases := []struct {
		in        string
		key, val  string
		ok, isErr bool
	}{
		{"# comment", "", "", false, false},
		{"", "", "", false, false},
		{"A=1", "A", "1", true, false},
		{"export B = two ", "B", "two", true, false},
		{`C="quoted value"`, "C", "quoted value", true, false},
		{"D=", "D", "", true, false},
		{"novalue", "", "", false, true},
	}
	for _, c := range cases {
		k, v, ok, err := parseEnvLine(c.in)
		if (err != nil) != c.isErr || ok != c.ok || k != c.key || v != c.val {
			t.Errorf("parseEnvLine(%q) = %q,%q,%v,%v", c.in, k, v, ok, err)
		}
	}
}
