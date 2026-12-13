// Package config loads application configuration from environment variables.
package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Environment names.
const (
	EnvDevelopment = "development"
	EnvProduction  = "production"
)

// Config holds all runtime configuration. It is built once at startup and
// passed explicitly to the components that need it.
type Config struct {
	App        AppConfig
	DB         DBConfig
	Session    SessionConfig
	OpenAI     OpenAIConfig
	OCR        OCRConfig
	Storage    StorageConfig
	Processing ProcessingConfig
}

type AppConfig struct {
	Env      string
	Port     int
	BaseURL  string
	LogLevel slog.Level
}

type DBConfig struct {
	URL          string
	MaxOpenConns int
	MaxIdleConns int
}

type SessionConfig struct {
	// Secret signs CSRF tokens. It must stay stable across restarts.
	Secret          string
	CookieName      string
	Duration        time.Duration
	CleanupInterval time.Duration
}

// OpenAIConfig is loaded now so configuration is documented in one place;
// it is required once AI extraction is enabled in a later phase.
type OpenAIConfig struct {
	APIKey string
	Model  string
}

// OCRConfig configures Tesseract. An empty TesseractPath means "find
// tesseract on PATH or in its usual install location".
type OCRConfig struct {
	TesseractPath string
	Language      string
	// Timeout bounds a single Tesseract run.
	Timeout time.Duration
}

// StorageConfig controls where uploaded receipts are stored (Phase 2).
type StorageConfig struct {
	ReceiptPath    string
	MaxUploadBytes int64
}

// ProcessingConfig controls background text extraction (and, later, AI
// extraction).
type ProcessingConfig struct {
	// MaxRetries is how often a temporary failure is retried automatically.
	MaxRetries int
	// Workers is the number of receipts processed concurrently.
	Workers int
	// Timeout bounds the processing of one receipt.
	Timeout time.Duration
	// PollInterval is how often idle workers check for queued receipts.
	PollInterval time.Duration
}

// IsProduction reports whether the app runs in production mode.
func (c AppConfig) IsProduction() bool { return c.Env == EnvProduction }

// Addr returns the listen address for the HTTP server.
func (c AppConfig) Addr() string { return fmt.Sprintf(":%d", c.Port) }

// Load reads configuration from the process environment.
func Load() (*Config, error) {
	return LoadFrom(os.LookupEnv)
}

// LookupFunc matches os.LookupEnv so tests can supply their own environment.
type LookupFunc func(key string) (string, bool)

// LoadFrom reads configuration using the given lookup function. All problems
// are collected and returned together so a misconfigured deployment fails
// with one clear message.
func LoadFrom(lookup LookupFunc) (*Config, error) {
	r := reader{lookup: lookup}

	cfg := &Config{
		App: AppConfig{
			Env:      r.str("APP_ENV", EnvDevelopment),
			Port:     r.integer("APP_PORT", 8080),
			BaseURL:  r.str("APP_BASE_URL", "http://localhost:8080"),
			LogLevel: r.logLevel("LOG_LEVEL", slog.LevelInfo),
		},
		DB: DBConfig{
			URL:          r.required("DATABASE_URL"),
			MaxOpenConns: r.integer("DB_MAX_OPEN_CONNS", 25),
			MaxIdleConns: r.integer("DB_MAX_IDLE_CONNS", 5),
		},
		Session: SessionConfig{
			Secret:          r.required("SESSION_SECRET"),
			CookieName:      r.str("SESSION_COOKIE_NAME", "receiptiq_session"),
			Duration:        r.duration("SESSION_DURATION", 7*24*time.Hour),
			CleanupInterval: r.duration("SESSION_CLEANUP_INTERVAL", time.Hour),
		},
		OpenAI: OpenAIConfig{
			APIKey: r.str("OPENAI_API_KEY", ""),
			Model:  r.str("OPENAI_MODEL", ""),
		},
		OCR: OCRConfig{
			TesseractPath: r.str("TESSERACT_PATH", ""),
			Language:      r.str("OCR_LANGUAGE", "eng"),
			Timeout:       r.duration("OCR_TIMEOUT", time.Minute),
		},
		Storage: StorageConfig{
			ReceiptPath:    r.str("RECEIPT_STORAGE_PATH", "./data/receipts"),
			MaxUploadBytes: int64(r.integer("MAX_UPLOAD_SIZE_MB", 15)) << 20,
		},
		Processing: ProcessingConfig{
			MaxRetries:   r.integer("MAX_PROCESSING_RETRIES", 3),
			Workers:      r.integer("PROCESSING_WORKERS", 2),
			Timeout:      r.duration("PROCESSING_TIMEOUT", 5*time.Minute),
			PollInterval: r.duration("PROCESSING_POLL_INTERVAL", 10*time.Second),
		},
	}

	cfg.validate(&r)
	if len(r.errs) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n  - %s", strings.Join(r.errs, "\n  - "))
	}
	return cfg, nil
}

// placeholderSecret is the value shipped in .env.example; refusing it stops
// deployments from running with a publicly known secret.
const placeholderSecret = "replace_with_a_secure_random_secret"

func (c *Config) validate(r *reader) {
	switch c.App.Env {
	case EnvDevelopment, EnvProduction:
	default:
		r.fail("APP_ENV must be %q or %q, got %q", EnvDevelopment, EnvProduction, c.App.Env)
	}
	if c.App.Port < 1 || c.App.Port > 65535 {
		r.fail("APP_PORT must be between 1 and 65535")
	}
	if u, err := url.Parse(c.App.BaseURL); err != nil || u.Scheme == "" || u.Host == "" {
		r.fail("APP_BASE_URL must be an absolute URL such as https://receiptiq.example.com")
	}
	if c.DB.URL != "" {
		if u, err := url.Parse(c.DB.URL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
			r.fail("DATABASE_URL must be a postgres:// URL")
		}
	}
	switch {
	case c.Session.Secret == "":
		// already reported as missing
	case c.Session.Secret == placeholderSecret:
		r.fail("SESSION_SECRET is still the example value; generate one with `openssl rand -hex 32`")
	case len(c.Session.Secret) < 32:
		r.fail("SESSION_SECRET must be at least 32 characters")
	}
	if c.Session.Duration < time.Minute {
		r.fail("SESSION_DURATION must be at least 1m")
	}
	if c.Session.CleanupInterval < time.Minute {
		r.fail("SESSION_CLEANUP_INTERVAL must be at least 1m")
	}
	if c.Session.CookieName == "" {
		r.fail("SESSION_COOKIE_NAME must not be empty")
	}
	if c.Storage.ReceiptPath == "" {
		r.fail("RECEIPT_STORAGE_PATH must not be empty")
	}
	if c.Storage.MaxUploadBytes <= 0 {
		r.fail("MAX_UPLOAD_SIZE_MB must be positive")
	}
	if c.Processing.MaxRetries < 0 || c.Processing.MaxRetries > 20 {
		r.fail("MAX_PROCESSING_RETRIES must be between 0 and 20")
	}
	if c.Processing.Workers < 1 || c.Processing.Workers > 32 {
		r.fail("PROCESSING_WORKERS must be between 1 and 32")
	}
	if c.Processing.Timeout < 10*time.Second {
		r.fail("PROCESSING_TIMEOUT must be at least 10s")
	}
	if c.Processing.PollInterval < time.Second {
		r.fail("PROCESSING_POLL_INTERVAL must be at least 1s")
	}
	if c.OCR.Timeout < time.Second {
		r.fail("OCR_TIMEOUT must be at least 1s")
	}
	if c.OCR.Timeout > c.Processing.Timeout {
		r.fail("OCR_TIMEOUT must not be longer than PROCESSING_TIMEOUT")
	}
	if !ocrLanguageRe.MatchString(c.OCR.Language) {
		r.fail("OCR_LANGUAGE must be Tesseract language codes such as eng or eng+swa, got %q", c.OCR.Language)
	}
}

// ocrLanguageRe matches Tesseract language specs like "eng" or "eng+swa".
// It is validated because the value is later passed to the tesseract binary.
var ocrLanguageRe = regexp.MustCompile(`^[a-z_]{3,16}(\+[a-z_]{3,16})*$`)

// reader wraps a lookup function and accumulates errors.
type reader struct {
	lookup LookupFunc
	errs   []string
}

func (r *reader) fail(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *reader) raw(key string) (string, bool) {
	v, ok := r.lookup(key)
	v = strings.TrimSpace(v)
	return v, ok && v != ""
}

func (r *reader) str(key, def string) string {
	if v, ok := r.raw(key); ok {
		return v
	}
	return def
}

func (r *reader) required(key string) string {
	v, ok := r.raw(key)
	if !ok {
		r.fail("%s is required", key)
	}
	return v
}

func (r *reader) integer(key string, def int) int {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		r.fail("%s must be an integer, got %q", key, v)
		return def
	}
	return n
}

func (r *reader) duration(key string, def time.Duration) time.Duration {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		r.fail("%s must be a duration such as 30m or 24h, got %q", key, v)
		return def
	}
	return d
}

func (r *reader) logLevel(key string, def slog.Level) slog.Level {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(v)); err != nil {
		r.fail("%s must be one of debug, info, warn, error, got %q", key, v)
		return def
	}
	return lvl
}
