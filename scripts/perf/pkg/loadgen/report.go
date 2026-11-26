package loadgen

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type Summary struct {
	Scenario   string                   `json:"scenario"`
	StartedAt  time.Time                `json:"started_at"`
	EndedAt    time.Time                `json:"ended_at"`
	DurationMs int64                    `json:"duration_ms"`
	Config     map[string]any           `json:"config"`
	Overall    MetricSummary            `json:"overall"`
	Workloads  map[string]MetricSummary `json:"workloads"`
}

type MetricSummary struct {
	Requests     int64       `json:"requests"`
	Success      int64       `json:"success"`
	Status2xx    int64       `json:"status_2xx"`
	Status4xx    int64       `json:"status_4xx"`
	Status5xx    int64       `json:"status_5xx"`
	StatusOther  int64       `json:"status_other"`
	Errors       int64       `json:"errors"`
	SuccessRate  float64     `json:"success_rate"`
	ErrorRate    float64     `json:"error_rate"`
	ThroughputRPS float64    `json:"throughput_rps"`
	LatencyMs    Quantiles   `json:"latency_ms"`
	TTFBMs       Quantiles   `json:"ttfb_ms"`
	ErrorSamples []string    `json:"error_samples,omitempty"`
}

type Quantiles struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
}

type metricStore struct {
	mu           sync.Mutex
	requests     int64
	success      int64
	status2xx    int64
	status4xx    int64
	status5xx    int64
	statusOther  int64
	errors       int64
	latenciesMs  []float64
	ttfbMs       []float64
	errorSamples []string
}

func newMetricStore() *metricStore {
	return &metricStore{
		latenciesMs: make([]float64, 0, 1024),
		ttfbMs:      make([]float64, 0, 1024),
	}
}

func (m *metricStore) record(status int, latency, ttfb time.Duration, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.requests++
	if latency > 0 {
		m.latenciesMs = append(m.latenciesMs, float64(latency.Milliseconds()))
	}
	if ttfb > 0 {
		m.ttfbMs = append(m.ttfbMs, float64(ttfb.Milliseconds()))
	}

	switch {
	case status >= 200 && status < 300:
		m.status2xx++
		if err == nil {
			m.success++
		}
	case status >= 400 && status < 500:
		m.status4xx++
	case status >= 500:
		m.status5xx++
	default:
		if status != 0 {
			m.statusOther++
		}
	}

	if err != nil {
		m.errors++
		if len(m.errorSamples) < 20 {
			m.errorSamples = append(m.errorSamples, err.Error())
		}
	}
}

func (m *metricStore) snapshot(total time.Duration) MetricSummary {
	m.mu.Lock()
	defer m.mu.Unlock()

	requests := m.requests
	successRate := 0.0
	errorRate := 0.0
	throughput := 0.0
	if requests > 0 {
		successRate = float64(m.success) / float64(requests)
		errorRate = float64(requests-m.success) / float64(requests)
	}
	if total > 0 {
		throughput = float64(requests) / total.Seconds()
	}

	return MetricSummary{
		Requests:      requests,
		Success:       m.success,
		Status2xx:     m.status2xx,
		Status4xx:     m.status4xx,
		Status5xx:     m.status5xx,
		StatusOther:   m.statusOther,
		Errors:        m.errors,
		SuccessRate:   successRate,
		ErrorRate:     errorRate,
		ThroughputRPS: throughput,
		LatencyMs:     quantiles(m.latenciesMs),
		TTFBMs:        quantiles(m.ttfbMs),
		ErrorSamples:  append([]string(nil), m.errorSamples...),
	}
}

func quantiles(values []float64) Quantiles {
	if len(values) == 0 {
		return Quantiles{}
	}
	cp := append([]float64(nil), values...)
	sort.Float64s(cp)
	return Quantiles{
		P50: percentile(cp, 0.50),
		P95: percentile(cp, 0.95),
		P99: percentile(cp, 0.99),
	}
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(float64(len(sorted)-1) * p)
	return sorted[idx]
}

func WriteSummary(reportDir string, summary *Summary) error {
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(reportDir, "summary.json")
	data, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func WriteRunNotes(reportDir string, cfg Config, summary *Summary) error {
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return err
	}
	env := filepath.Join(reportDir, "env.txt")
	notes := filepath.Join(reportDir, "notes.txt")
	envContent := fmt.Sprintf("scenario=%s\nbase_url=%s\nduration=%s\nworkers=%d\nreport_dir=%s\n", cfg.Scenario, cfg.BaseURL, cfg.Duration, cfg.Workers, cfg.ReportDir)
	if err := os.WriteFile(env, []byte(envContent), 0o644); err != nil {
		return err
	}
	noteContent := fmt.Sprintf("started_at=%s\nended_at=%s\noverall_requests=%d\noverall_success_rate=%.4f\n", summary.StartedAt.Format(time.RFC3339), summary.EndedAt.Format(time.RFC3339), summary.Overall.Requests, summary.Overall.SuccessRate)
	return os.WriteFile(notes, []byte(noteContent), 0o644)
}

func ReadSummary(path string) (*Summary, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var summary Summary
	if err := json.Unmarshal(data, &summary); err != nil {
		return nil, err
	}
	return &summary, nil
}
