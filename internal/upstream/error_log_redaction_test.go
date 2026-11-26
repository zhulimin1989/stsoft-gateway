package upstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

func TestUpstreamErrorLogContainsOnlyRedactedBodySummary(t *testing.T) {
	const secret = "TOP-SECRET-PROMPT-AND-TOOL-ARGUMENT"
	body := []byte(`{"error":{"message":"` + secret + `","type":"invalid_request_error","code":"bad_prompt"}}`)

	tests := []struct {
		name   string
		invoke func(t *testing.T, upstreamURL string)
	}{
		{
			name: "synchronous",
			invoke: func(t *testing.T, upstreamURL string) {
				tr := newTestTransport(TransportOptions{TimeoutMs: 5000})
				result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
					ProviderID: "openai", BaseURL: upstreamURL, APIKey: "test-key",
				}), testRC())
				if result.StatusCode != http.StatusBadRequest {
					t.Fatalf("status = %d, want %d", result.StatusCode, http.StatusBadRequest)
				}
			},
		},
		{
			name: "sse",
			invoke: func(t *testing.T, upstreamURL string) {
				tr := newTestTransport(TransportOptions{StreamTimeoutMs: 5000})
				rc := testRC()
				rc.Std.Stream = true
				result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
					ProviderID: "openai", BaseURL: upstreamURL, APIKey: "test-key",
				}), rc, httptest.NewRecorder())
				if result.StatusCode != http.StatusBadRequest {
					t.Fatalf("status = %d, want %d", result.StatusCode, http.StatusBadRequest)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write(body)
			}))
			defer up.Close()

			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			defer slog.SetDefault(previous)

			tt.invoke(t, up.URL)
			if strings.Contains(logs.String(), secret) {
				t.Fatalf("upstream error log leaked provider body: %s", logs.String())
			}

			record := findJSONLogRecord(t, logs.Bytes(), "upstream error response")
			if _, exists := record["upstream_body"]; exists {
				t.Fatalf("upstream error log contains forbidden upstream_body field: %+v", record)
			}
			if record["body_size"] != float64(len(body)) {
				t.Fatalf("body_size = %v, want %d", record["body_size"], len(body))
			}
			summary, ok := record["body_redacted"].(string)
			if !ok || !strings.Contains(summary, "error_type=invalid_request_error") || !strings.Contains(summary, "error_code=bad_prompt") {
				t.Fatalf("body_redacted lacks structural diagnostics: %v", record["body_redacted"])
			}
		})
	}
}

func findJSONLogRecord(t *testing.T, data []byte, message string) map[string]any {
	t.Helper()
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		var record map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatalf("decode slog record: %v", err)
		}
		if record["msg"] == message {
			return record
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan slog records: %v", err)
	}
	t.Fatalf("log message %q not found in %s", message, data)
	return nil
}
