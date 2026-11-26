package loadgen

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"strings"
	"time"
)

type Workload struct {
	Name        string
	Rate        int
	BuildRequest func(context.Context, *rand.Rand, int64) (*http.Request, error)
}

type BackgroundAction struct {
	Name  string
	Every time.Duration
	Run   func(context.Context) error
}

type ScenarioPlan struct {
	Name       string
	Duration   time.Duration
	Workloads  []Workload
	Background []BackgroundAction
}

func BuildScenario(cfg Config) (ScenarioPlan, error) {
	singleBody, err := loadBody(cfg.RequestBodyFile, defaultChatBody)
	if err != nil {
		return ScenarioPlan{}, err
	}
	chatBody, err := loadBody(cfg.ChatBodyFile, defaultMixedChatBody)
	if err != nil {
		return ScenarioPlan{}, err
	}
	streamBody, err := loadBody(cfg.StreamBodyFile, defaultStreamBody)
	if err != nil {
		return ScenarioPlan{}, err
	}
	embedBody, err := loadBody(cfg.EmbedBodyFile, defaultEmbedBody)
	if err != nil {
		return ScenarioPlan{}, err
	}

	buildChat := func(token string, body []byte, path string) func(context.Context, *rand.Rand, int64) (*http.Request, error) {
		return func(ctx context.Context, _ *rand.Rand, _ int64) (*http.Request, error) {
			return newJSONRequest(ctx, cfg.BaseURL, path, token, body)
		}
	}

	switch strings.ToUpper(cfg.Scenario) {
	case "S1":
		return ScenarioPlan{
			Name:     "S1",
			Duration: cfg.Duration,
			Workloads: []Workload{
				{Name: "nonstream_baseline", Rate: cfg.Rate, BuildRequest: buildChat(cfg.AuthToken, singleBody, cfg.ChatPath)},
			},
		}, nil
	case "S2":
		return ScenarioPlan{
			Name:     "S2",
			Duration: cfg.Duration,
			Workloads: []Workload{
				{
					Name: "hot_key",
					Rate: cfg.Rate,
					BuildRequest: func(ctx context.Context, rng *rand.Rand, _ int64) (*http.Request, error) {
						token := cfg.ColdAuthToken
						if rng.Float64() < cfg.HotRatio {
							token = cfg.HotAuthToken
						}
						if token == "" {
							token = cfg.AuthToken
						}
						return newJSONRequest(ctx, cfg.BaseURL, cfg.ChatPath, token, singleBody)
					},
				},
			},
		}, nil
	case "S3":
		return ScenarioPlan{
			Name:     "S3",
			Duration: cfg.Duration,
			Workloads: []Workload{
				{Name: "stream_baseline", Rate: cfg.Rate, BuildRequest: buildChat(cfg.AuthToken, streamBody, cfg.ChatPath)},
			},
		}, nil
	case "S4":
		return ScenarioPlan{
			Name:     "S4",
			Duration: cfg.Duration,
			Workloads: []Workload{
				{Name: "chat_nonstream", Rate: cfg.ChatRate, BuildRequest: buildChat(cfg.AuthToken, chatBody, cfg.ChatPath)},
				{Name: "chat_stream", Rate: cfg.StreamRate, BuildRequest: buildChat(cfg.AuthToken, streamBody, cfg.ChatPath)},
				{Name: "embeddings", Rate: cfg.EmbedRate, BuildRequest: buildChat(cfg.AuthToken, embedBody, cfg.EmbedPath)},
			},
		}, nil
	case "S5":
		return ScenarioPlan{
			Name:     "S5",
			Duration: cfg.Duration,
			Workloads: []Workload{
				{Name: "fallback_pressure", Rate: cfg.Rate, BuildRequest: buildChat(cfg.AuthToken, singleBody, cfg.ChatPath)},
			},
		}, nil
	case "S6":
		plan := ScenarioPlan{
			Name:     "S6",
			Duration: cfg.Duration,
			Workloads: []Workload{
				{Name: "config_reload_traffic", Rate: cfg.Rate, BuildRequest: buildChat(cfg.AuthToken, singleBody, cfg.ChatPath)},
			},
		}
		if cfg.AdminReloadPath != "" && cfg.ReloadEvery > 0 {
			plan.Background = append(plan.Background, BackgroundAction{
				Name:  "config_reload_tick",
				Every: cfg.ReloadEvery,
				Run: func(ctx context.Context) error {
					req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.BaseURL, "/")+cfg.AdminReloadPath, bytes.NewReader([]byte("{}")))
					if err != nil {
						return err
					}
					req.Header.Set("Content-Type", "application/json")
					if cfg.AuthToken != "" {
						req.Header.Set("Authorization", "Bearer "+cfg.AuthToken)
					}
					client := &http.Client{Timeout: cfg.Timeout}
					resp, err := client.Do(req)
					if resp != nil {
						resp.Body.Close()
					}
					return err
				},
			})
		}
		return plan, nil
	case "S7":
		return ScenarioPlan{
			Name:     "S7",
			Duration: cfg.Duration,
			Workloads: []Workload{
				{Name: "redis_degradation", Rate: cfg.Rate, BuildRequest: buildChat(cfg.AuthToken, singleBody, cfg.ChatPath)},
			},
		}, nil
	case "S8":
		return ScenarioPlan{
			Name:     "S8",
			Duration: cfg.Duration,
			Workloads: []Workload{
				{Name: "soak_chat_nonstream", Rate: cfg.ChatRate, BuildRequest: buildChat(cfg.AuthToken, chatBody, cfg.ChatPath)},
				{Name: "soak_chat_stream", Rate: cfg.StreamRate, BuildRequest: buildChat(cfg.AuthToken, streamBody, cfg.ChatPath)},
				{Name: "soak_embeddings", Rate: cfg.EmbedRate, BuildRequest: buildChat(cfg.AuthToken, embedBody, cfg.EmbedPath)},
			},
		}, nil
	default:
		return ScenarioPlan{}, fmt.Errorf("unsupported scenario %q", cfg.Scenario)
	}
}

func loadBody(path, fallback string) ([]byte, error) {
	if path == "" {
		return []byte(fallback), nil
	}
	return os.ReadFile(path)
}

func newJSONRequest(ctx context.Context, baseURL, path, authToken string, body []byte) (*http.Request, error) {
	url := strings.TrimRight(baseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	return req, nil
}

const defaultChatBody = `{"model":"gpt-4o","stream":false,"messages":[{"role":"user","content":"Explain token gateway in 5 bullets."}],"max_tokens":256}`

const defaultMixedChatBody = `{"model":"gpt-4o","stream":false,"messages":[{"role":"user","content":"Explain gateway fallback in 5 bullets."}],"max_tokens":256}`

const defaultStreamBody = `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Stream a short answer about routing."}],"max_tokens":256}`

const defaultEmbedBody = `{"model":"text-embedding-3-large","input":["alpha","beta","gamma"]}`
