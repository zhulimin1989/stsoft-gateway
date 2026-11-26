package loadgen

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type Config struct {
	Scenario        string
	BaseURL         string
	ChatPath        string
	EmbedPath       string
	AdminReloadPath string

	AuthToken     string
	HotAuthToken  string
	ColdAuthToken string
	HotRatio      float64

	Duration    time.Duration
	Rate        int
	ChatRate    int
	StreamRate  int
	EmbedRate   int
	Workers     int
	Timeout     time.Duration
	ReloadEvery time.Duration

	RequestBodyFile string
	ChatBodyFile    string
	StreamBodyFile  string
	EmbedBodyFile   string
	ReportDir       string
}

func DefaultConfig() Config {
	return Config{
		Scenario:        envString("SCENARIO", "S1"),
		BaseURL:         envString("BASE_URL", "http://localhost:8080"),
		ChatPath:        envString("CHAT_PATH", "/v1/chat/completions"),
		EmbedPath:       envString("EMBED_PATH", "/v1/embeddings"),
		AdminReloadPath: envString("ADMIN_RELOAD_PATH", ""),
		AuthToken:       envString("AUTH_TOKEN", ""),
		HotAuthToken:    envString("HOT_AUTH_TOKEN", ""),
		ColdAuthToken:   envString("COLD_AUTH_TOKEN", ""),
		HotRatio:        envFloat("HOT_RATIO", 0.90),
		Duration:        envDuration("DURATION", 10*time.Minute),
		Rate:            envInt("RATE", 200),
		ChatRate:        envInt("CHAT_RATE", 120),
		StreamRate:      envInt("STREAM_RATE", 40),
		EmbedRate:       envInt("EMBED_RATE", 30),
		Workers:         envInt("WORKERS", 256),
		Timeout:         envDuration("TIMEOUT", 90*time.Second),
		ReloadEvery:     envDuration("RELOAD_EVERY", 5*time.Second),
		RequestBodyFile: envString("REQUEST_BODY_FILE", ""),
		ChatBodyFile:    envString("CHAT_BODY_FILE", ""),
		StreamBodyFile:  envString("STREAM_BODY_FILE", ""),
		EmbedBodyFile:   envString("EMBED_BODY_FILE", ""),
		ReportDir:       envString("REPORT_DIR", ""),
	}
}

func BindFlags(fs *flag.FlagSet, cfg *Config) {
	fs.StringVar(&cfg.Scenario, "scenario", cfg.Scenario, "Scenario name: S1..S8")
	fs.StringVar(&cfg.BaseURL, "base-url", cfg.BaseURL, "Gateway base URL")
	fs.StringVar(&cfg.ChatPath, "chat-path", cfg.ChatPath, "Chat completion path")
	fs.StringVar(&cfg.EmbedPath, "embed-path", cfg.EmbedPath, "Embeddings path")
	fs.StringVar(&cfg.AdminReloadPath, "admin-reload-path", cfg.AdminReloadPath, "Admin reload path for S6")
	fs.StringVar(&cfg.AuthToken, "auth-token", cfg.AuthToken, "Default auth token")
	fs.StringVar(&cfg.HotAuthToken, "hot-auth-token", cfg.HotAuthToken, "Hot-key auth token for S2")
	fs.StringVar(&cfg.ColdAuthToken, "cold-auth-token", cfg.ColdAuthToken, "Cold-key auth token for S2")
	fs.Float64Var(&cfg.HotRatio, "hot-ratio", cfg.HotRatio, "Hot traffic ratio for S2")
	fs.DurationVar(&cfg.Duration, "duration", cfg.Duration, "Scenario duration")
	fs.IntVar(&cfg.Rate, "rate", cfg.Rate, "Default request rate for single-workload scenarios")
	fs.IntVar(&cfg.ChatRate, "chat-rate", cfg.ChatRate, "Chat non-stream rate for S4/S8")
	fs.IntVar(&cfg.StreamRate, "stream-rate", cfg.StreamRate, "Chat stream rate for S4/S8")
	fs.IntVar(&cfg.EmbedRate, "embed-rate", cfg.EmbedRate, "Embeddings rate for S4/S8")
	fs.IntVar(&cfg.Workers, "workers", cfg.Workers, "Maximum in-flight requests in the harness")
	fs.DurationVar(&cfg.Timeout, "timeout", cfg.Timeout, "Per-request timeout")
	fs.DurationVar(&cfg.ReloadEvery, "reload-every", cfg.ReloadEvery, "Reload tick interval for S6")
	fs.StringVar(&cfg.RequestBodyFile, "request-body-file", cfg.RequestBodyFile, "Body file for single request scenarios")
	fs.StringVar(&cfg.ChatBodyFile, "chat-body-file", cfg.ChatBodyFile, "Chat body file for mixed scenarios")
	fs.StringVar(&cfg.StreamBodyFile, "stream-body-file", cfg.StreamBodyFile, "Stream body file for streaming scenarios")
	fs.StringVar(&cfg.EmbedBodyFile, "embed-body-file", cfg.EmbedBodyFile, "Embedding body file for mixed scenarios")
	fs.StringVar(&cfg.ReportDir, "report-dir", cfg.ReportDir, "Output directory for report artifacts")
}

func (c *Config) Finalize(now time.Time) {
	if c.ReportDir == "" {
		c.ReportDir = DefaultReportDir(c.Scenario, now)
	}
}

func (c Config) Validate() error {
	if c.BaseURL == "" {
		return fmt.Errorf("base URL is required")
	}
	if c.Duration <= 0 {
		return fmt.Errorf("duration must be > 0")
	}
	if c.Workers <= 0 {
		return fmt.Errorf("workers must be > 0")
	}
	if c.Timeout <= 0 {
		return fmt.Errorf("timeout must be > 0")
	}
	if c.HotRatio < 0 || c.HotRatio > 1 {
		return fmt.Errorf("hot ratio must be within [0,1]")
	}
	return nil
}

func (c Config) Redacted() map[string]any {
	return map[string]any{
		"scenario":          c.Scenario,
		"base_url":          c.BaseURL,
		"chat_path":         c.ChatPath,
		"embed_path":        c.EmbedPath,
		"admin_reload_path": c.AdminReloadPath,
		"hot_ratio":         c.HotRatio,
		"duration":          c.Duration.String(),
		"rate":              c.Rate,
		"chat_rate":         c.ChatRate,
		"stream_rate":       c.StreamRate,
		"embed_rate":        c.EmbedRate,
		"workers":           c.Workers,
		"timeout":           c.Timeout.String(),
		"reload_every":      c.ReloadEvery.String(),
		"request_body_file": c.RequestBodyFile,
		"chat_body_file":    c.ChatBodyFile,
		"stream_body_file":  c.StreamBodyFile,
		"embed_body_file":   c.EmbedBodyFile,
		"report_dir":        c.ReportDir,
		"has_auth_token":    c.AuthToken != "",
		"has_hot_token":     c.HotAuthToken != "",
		"has_cold_token":    c.ColdAuthToken != "",
	}
}

func DefaultReportDir(scenario string, now time.Time) string {
	return filepath.Join(
		"scripts",
		"perf",
		"report",
		"runs",
		now.Format("2006-01-02"),
		scenario,
		now.Format("150405"),
	)
}

func envString(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envFloat(key string, fallback float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return fallback
	}
	return n
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}
