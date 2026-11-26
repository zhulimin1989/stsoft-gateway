package conformance

import (
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	chatprotocol "github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestOpenAICompatibleStreamFixtures(t *testing.T) {
	paths := []string{
		"testdata/deepseek_stream_reasoning_usage.json",
		"testdata/glm_stream_tool_calls.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			events := parseStreamEventsForFixture(t, fixture)
			if got := collectTextDeltas(events); !reflect.DeepEqual(got, fixture.Stream.ExpectedTextDeltas) {
				t.Fatalf("text deltas=%v, want %v", got, fixture.Stream.ExpectedTextDeltas)
			}
			if got := collectReasoningDeltas(events); !reflect.DeepEqual(got, fixture.Stream.ExpectedReasoningDeltas) {
				t.Fatalf("reasoning deltas=%v, want %v", got, fixture.Stream.ExpectedReasoningDeltas)
			}
			if got := collectToolCallDeltas(events); !reflect.DeepEqual(got, fixture.Stream.ExpectedToolCallDeltas) {
				t.Fatalf("tool call deltas=%+v, want %+v", got, fixture.Stream.ExpectedToolCallDeltas)
			}
			if fixture.Stream.ExpectUsageOnlyEvent && !hasUsageOnlyEvent(events) {
				t.Fatalf("expected usage-only event, got %+v", events)
			}
			if fixture.Stream.ExpectDone && !hasDoneEvent(events) {
				t.Fatalf("expected done event, got %+v", events)
			}
			for key, want := range fixture.Stream.ExpectedUsageTokenExtras {
				got, ok := findUsageTokenExtra(events, key)
				if !ok || got != want {
					t.Fatalf("usage token extra[%s]=%d ok=%v, want %d; events=%+v", key, got, ok, want, events)
				}
			}
		})
	}
}

func TestFixtureValidator_CoversOpenAICompatibleStreamFixtures(t *testing.T) {
	result := ValidateFixtureDir("testdata", ValidationOptions{
		RequireFixtures:   true,
		RequiredProviders: []string{"deepseek", "zhipu"},
		RequiredScenarios: []string{"stream_reasoning_usage", "stream_tool_calls"},
	})
	if len(result.Failures) != 0 {
		t.Fatalf("fixture validation failures: %v", result.Failures)
	}
}

func parseStreamEventsForFixture(t *testing.T, fixture Fixture) []*model.StandardStreamEvent {
	t.Helper()
	adapter := chatprotocol.NewOpenAI()
	var events []*model.StandardStreamEvent
	for _, raw := range fixture.Stream.RawEvents {
		parsed, err := adapter.ParseSSEEvents([]byte(raw))
		if err != nil {
			t.Fatalf("ParseSSEEvents(%q): %v", raw, err)
		}
		events = append(events, parsed...)
	}
	return events
}

func collectTextDeltas(events []*model.StandardStreamEvent) []string {
	var out []string
	for _, event := range events {
		if event.TextDelta != "" {
			out = append(out, event.TextDelta)
		}
	}
	return out
}

func collectReasoningDeltas(events []*model.StandardStreamEvent) []string {
	var out []string
	for _, event := range events {
		if event.ReasoningDelta != "" {
			out = append(out, event.ReasoningDelta)
		}
	}
	return out
}

func collectToolCallDeltas(events []*model.StandardStreamEvent) []ToolCallDelta {
	var out []ToolCallDelta
	for _, event := range events {
		for _, delta := range event.ToolCallDeltas {
			out = append(out, ToolCallDelta{
				Index:     delta.Index,
				ID:        delta.ID,
				Type:      delta.Type,
				Name:      delta.Function.Name,
				Arguments: delta.Function.Arguments,
			})
		}
	}
	return out
}

func hasUsageOnlyEvent(events []*model.StandardStreamEvent) bool {
	for _, event := range events {
		if event.Usage != nil && event.TextDelta == "" && event.ReasoningDelta == "" && len(event.ToolCallDeltas) == 0 {
			return true
		}
	}
	return false
}

func hasDoneEvent(events []*model.StandardStreamEvent) bool {
	for _, event := range events {
		if event.Done {
			return true
		}
	}
	return false
}

func findUsageTokenExtra(events []*model.StandardStreamEvent, key string) (int64, bool) {
	for _, event := range events {
		if event.Usage == nil || event.Usage.TokenExtras == nil {
			continue
		}
		value, ok := event.Usage.TokenExtras[key]
		if ok {
			return value, true
		}
	}
	return 0, false
}
