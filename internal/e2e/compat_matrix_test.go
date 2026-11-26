package e2e

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type compatMatrixCell struct {
	Inbound    string
	Upstream   string
	Capability string
}

type compatCoverageEntry struct {
	Cell     compatMatrixCell
	TestName string
}

type compatMatrixPair struct {
	Inbound      string
	Upstream     string
	Capabilities []string
}

func (c compatMatrixCell) key() string {
	return c.Inbound + "->" + c.Upstream + ":" + c.Capability
}

var compatCapabilities = []string{
	"chat",
	"stream",
	"tools",
	"streaming_tools",
	"json_mode",
	"vision",
}

// committedCompatibilityPairs is the executable version of the current
// protocol-compatibility commitment. Every listed (inbound, upstream,
// capability) cell must be backed by at least one concrete E2E test below.
var committedCompatibilityPairs = []compatMatrixPair{
	{Inbound: "openai", Upstream: "openai", Capabilities: compatCapabilities},
	{Inbound: "openai", Upstream: "anthropic", Capabilities: compatCapabilities},
	{Inbound: "openai", Upstream: "gemini", Capabilities: compatCapabilities},
	{Inbound: "anthropic", Upstream: "anthropic", Capabilities: compatCapabilities},
	{Inbound: "anthropic", Upstream: "openai", Capabilities: compatCapabilities},
	{Inbound: "anthropic", Upstream: "gemini", Capabilities: compatCapabilities},
	{Inbound: "gemini", Upstream: "gemini", Capabilities: compatCapabilities},
	{Inbound: "gemini", Upstream: "openai", Capabilities: compatCapabilities},
	{Inbound: "gemini", Upstream: "anthropic", Capabilities: compatCapabilities},
	{Inbound: "glm", Upstream: "zhipu", Capabilities: compatCapabilities},
	{Inbound: "responses", Upstream: "openai", Capabilities: compatCapabilities},
	{Inbound: "responses", Upstream: "anthropic", Capabilities: compatCapabilities},
	{Inbound: "responses", Upstream: "gemini", Capabilities: compatCapabilities},
}

// committedCompatibilityCoverage ties each supported matrix cell to the exact
// E2E test that currently exercises it. If a future refactor removes or renames
// a case, this table must be updated alongside the tests.
var committedCompatibilityCoverage = []compatCoverageEntry{
	{Cell: compatMatrixCell{"openai", "openai", "chat"}, TestName: "TestE2E_OpenAIInboundToOpenAICompat"},
	{Cell: compatMatrixCell{"openai", "openai", "stream"}, TestName: "TestE2E_Stream_OpenAI"},
	{Cell: compatMatrixCell{"openai", "openai", "tools"}, TestName: "TestE2E_OpenAIInboundWithTools"},
	{Cell: compatMatrixCell{"openai", "openai", "streaming_tools"}, TestName: "TestE2E_Stream_OpenAIStreamingTools"},
	{Cell: compatMatrixCell{"openai", "openai", "json_mode"}, TestName: "TestE2E_OpenAIInboundJSONMode"},
	{Cell: compatMatrixCell{"openai", "openai", "vision"}, TestName: "TestE2E_OpenAIInboundWithVision"},

	{Cell: compatMatrixCell{"openai", "anthropic", "chat"}, TestName: "TestE2E_OpenAIInboundToAnthropicUpstream"},
	{Cell: compatMatrixCell{"openai", "anthropic", "stream"}, TestName: "TestE2E_Stream_OpenAIInboundToAnthropicUpstream"},
	{Cell: compatMatrixCell{"openai", "anthropic", "tools"}, TestName: "TestE2E_OpenAIInboundToolsToAnthropicUpstream"},
	{Cell: compatMatrixCell{"openai", "anthropic", "streaming_tools"}, TestName: "TestE2E_Stream_OpenAIInboundStreamingToolsToAnthropicUpstream"},
	{Cell: compatMatrixCell{"openai", "anthropic", "json_mode"}, TestName: "TestE2E_OpenAIInboundJSONModeToAnthropicUpstream"},
	{Cell: compatMatrixCell{"openai", "anthropic", "vision"}, TestName: "TestE2E_OpenAIInboundVisionToAnthropicUpstream"},

	{Cell: compatMatrixCell{"openai", "gemini", "chat"}, TestName: "TestE2E_OpenAIInboundToGeminiUpstream"},
	{Cell: compatMatrixCell{"openai", "gemini", "stream"}, TestName: "TestE2E_Stream_OpenAIInboundToGeminiUpstream"},
	{Cell: compatMatrixCell{"openai", "gemini", "tools"}, TestName: "TestE2E_OpenAIInboundToolsToGeminiUpstream"},
	{Cell: compatMatrixCell{"openai", "gemini", "streaming_tools"}, TestName: "TestE2E_Stream_OpenAIInboundStreamingToolsToGeminiUpstream"},
	{Cell: compatMatrixCell{"openai", "gemini", "json_mode"}, TestName: "TestE2E_OpenAIInboundJSONModeToGeminiUpstream"},
	{Cell: compatMatrixCell{"openai", "gemini", "vision"}, TestName: "TestE2E_OpenAIInboundVisionToGeminiUpstream"},

	{Cell: compatMatrixCell{"anthropic", "anthropic", "chat"}, TestName: "TestE2E_AnthropicInboundToAnthropic"},
	{Cell: compatMatrixCell{"anthropic", "anthropic", "stream"}, TestName: "TestE2E_AnthropicInboundStreaming"},
	{Cell: compatMatrixCell{"anthropic", "anthropic", "tools"}, TestName: "TestE2E_AnthropicInboundToolUse"},
	{Cell: compatMatrixCell{"anthropic", "anthropic", "streaming_tools"}, TestName: "TestE2E_AnthropicInboundStreamingTools"},
	{Cell: compatMatrixCell{"anthropic", "anthropic", "json_mode"}, TestName: "TestE2E_AnthropicInboundJSONMode"},
	{Cell: compatMatrixCell{"anthropic", "anthropic", "vision"}, TestName: "TestE2E_AnthropicInboundVision"},

	{Cell: compatMatrixCell{"anthropic", "openai", "chat"}, TestName: "TestE2E_AnthropicInboundToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"anthropic", "openai", "stream"}, TestName: "TestE2E_Stream_AnthropicInboundToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"anthropic", "openai", "tools"}, TestName: "TestE2E_AnthropicInboundToolsToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"anthropic", "openai", "streaming_tools"}, TestName: "TestE2E_Stream_AnthropicInboundStreamingToolsToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"anthropic", "openai", "json_mode"}, TestName: "TestE2E_AnthropicInboundJSONModeToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"anthropic", "openai", "vision"}, TestName: "TestE2E_AnthropicInboundVisionToOpenAICompatUpstream"},

	{Cell: compatMatrixCell{"anthropic", "gemini", "chat"}, TestName: "TestE2E_AnthropicInboundToGeminiUpstream"},
	{Cell: compatMatrixCell{"anthropic", "gemini", "stream"}, TestName: "TestE2E_Stream_AnthropicInboundToGeminiUpstream"},
	{Cell: compatMatrixCell{"anthropic", "gemini", "tools"}, TestName: "TestE2E_AnthropicInboundToolsToGeminiUpstream"},
	{Cell: compatMatrixCell{"anthropic", "gemini", "streaming_tools"}, TestName: "TestE2E_Stream_AnthropicInboundStreamingToolsToGeminiUpstream"},
	{Cell: compatMatrixCell{"anthropic", "gemini", "json_mode"}, TestName: "TestE2E_AnthropicInboundJSONModeToGeminiUpstream"},
	{Cell: compatMatrixCell{"anthropic", "gemini", "vision"}, TestName: "TestE2E_AnthropicInboundVisionToGeminiUpstream"},

	{Cell: compatMatrixCell{"gemini", "gemini", "chat"}, TestName: "TestE2E_GeminiInboundToGemini"},
	{Cell: compatMatrixCell{"gemini", "gemini", "stream"}, TestName: "TestE2E_GeminiInboundStreaming"},
	{Cell: compatMatrixCell{"gemini", "gemini", "tools"}, TestName: "TestE2E_GeminiInboundFunctionCall"},
	{Cell: compatMatrixCell{"gemini", "gemini", "streaming_tools"}, TestName: "TestE2E_GeminiInboundStreamingTools"},
	{Cell: compatMatrixCell{"gemini", "gemini", "json_mode"}, TestName: "TestE2E_GeminiInboundJSONMode"},
	{Cell: compatMatrixCell{"gemini", "gemini", "vision"}, TestName: "TestE2E_GeminiInboundVision"},

	{Cell: compatMatrixCell{"gemini", "openai", "chat"}, TestName: "TestE2E_GeminiInboundToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"gemini", "openai", "stream"}, TestName: "TestE2E_Stream_GeminiInboundToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"gemini", "openai", "tools"}, TestName: "TestE2E_GeminiInboundToolsToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"gemini", "openai", "streaming_tools"}, TestName: "TestE2E_Stream_GeminiInboundStreamingToolsToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"gemini", "openai", "json_mode"}, TestName: "TestE2E_GeminiInboundJSONModeToOpenAICompatUpstream"},
	{Cell: compatMatrixCell{"gemini", "openai", "vision"}, TestName: "TestE2E_GeminiInboundVisionToOpenAICompatUpstream"},

	{Cell: compatMatrixCell{"gemini", "anthropic", "chat"}, TestName: "TestE2E_GeminiInboundToAnthropicUpstream"},
	{Cell: compatMatrixCell{"gemini", "anthropic", "stream"}, TestName: "TestE2E_Stream_GeminiInboundToAnthropicUpstream"},
	{Cell: compatMatrixCell{"gemini", "anthropic", "tools"}, TestName: "TestE2E_GeminiInboundToolsToAnthropicUpstream"},
	{Cell: compatMatrixCell{"gemini", "anthropic", "streaming_tools"}, TestName: "TestE2E_Stream_GeminiInboundStreamingToolsToAnthropicUpstream"},
	{Cell: compatMatrixCell{"gemini", "anthropic", "json_mode"}, TestName: "TestE2E_GeminiInboundJSONModeToAnthropicUpstream"},
	{Cell: compatMatrixCell{"gemini", "anthropic", "vision"}, TestName: "TestE2E_GeminiInboundVisionToAnthropicUpstream"},

	{Cell: compatMatrixCell{"glm", "zhipu", "chat"}, TestName: "TestE2E_ZhipuInboundEndpointAcceptsGLMSDKRequests"},
	{Cell: compatMatrixCell{"glm", "zhipu", "stream"}, TestName: "TestE2E_ZhipuNativeStream"},
	{Cell: compatMatrixCell{"glm", "zhipu", "tools"}, TestName: "TestE2E_ZhipuNativeTools"},
	{Cell: compatMatrixCell{"glm", "zhipu", "streaming_tools"}, TestName: "TestE2E_ZhipuNativeStreamingTools"},
	{Cell: compatMatrixCell{"glm", "zhipu", "json_mode"}, TestName: "TestE2E_ZhipuNativeJSONMode"},
	{Cell: compatMatrixCell{"glm", "zhipu", "vision"}, TestName: "TestE2E_ZhipuNativeVision"},

	{Cell: compatMatrixCell{"responses", "openai", "chat"}, TestName: "TestE2E_ResponsesInboundToOpenAIUpstream"},
	{Cell: compatMatrixCell{"responses", "openai", "stream"}, TestName: "TestE2E_ResponsesStream_OpenAIUpstream"},
	{Cell: compatMatrixCell{"responses", "openai", "tools"}, TestName: "TestE2E_ResponsesInboundToolsToOpenAIUpstream"},
	{Cell: compatMatrixCell{"responses", "openai", "streaming_tools"}, TestName: "TestE2E_ResponsesStreamTools_OpenAIUpstream"},
	{Cell: compatMatrixCell{"responses", "openai", "json_mode"}, TestName: "TestE2E_ResponsesInboundJSONModeToOpenAIUpstream"},
	{Cell: compatMatrixCell{"responses", "openai", "vision"}, TestName: "TestE2E_ResponsesInboundVisionToOpenAIUpstream"},

	{Cell: compatMatrixCell{"responses", "anthropic", "chat"}, TestName: "TestE2E_ResponsesInboundToAnthropicUpstream"},
	{Cell: compatMatrixCell{"responses", "anthropic", "stream"}, TestName: "TestE2E_ResponsesStream_AnthropicUpstream"},
	{Cell: compatMatrixCell{"responses", "anthropic", "tools"}, TestName: "TestE2E_ResponsesInboundToolsToAnthropicUpstream"},
	{Cell: compatMatrixCell{"responses", "anthropic", "streaming_tools"}, TestName: "TestE2E_ResponsesStreamTools_AnthropicUpstream"},
	{Cell: compatMatrixCell{"responses", "anthropic", "json_mode"}, TestName: "TestE2E_ResponsesInboundJSONModeToAnthropicUpstream"},
	{Cell: compatMatrixCell{"responses", "anthropic", "vision"}, TestName: "TestE2E_ResponsesInboundVisionToAnthropicUpstream"},

	{Cell: compatMatrixCell{"responses", "gemini", "chat"}, TestName: "TestE2E_ResponsesInboundToGeminiUpstream"},
	{Cell: compatMatrixCell{"responses", "gemini", "stream"}, TestName: "TestE2E_ResponsesStream_GeminiUpstream"},
	{Cell: compatMatrixCell{"responses", "gemini", "tools"}, TestName: "TestE2E_ResponsesInboundToolsToGeminiUpstream"},
	{Cell: compatMatrixCell{"responses", "gemini", "streaming_tools"}, TestName: "TestE2E_ResponsesStreamTools_GeminiUpstream"},
	{Cell: compatMatrixCell{"responses", "gemini", "json_mode"}, TestName: "TestE2E_ResponsesInboundJSONModeToGeminiUpstream"},
	{Cell: compatMatrixCell{"responses", "gemini", "vision"}, TestName: "TestE2E_ResponsesInboundVisionToGeminiUpstream"},
}

func TestE2E_CompatibilityMatrix_NoCommittedGaps(t *testing.T) {
	coverage := make(map[string]string, len(committedCompatibilityCoverage))
	for _, entry := range committedCompatibilityCoverage {
		coverage[entry.Cell.key()] = entry.TestName
	}

	var missing []string
	for _, pair := range committedCompatibilityPairs {
		for _, capability := range pair.Capabilities {
			cell := compatMatrixCell{
				Inbound:    pair.Inbound,
				Upstream:   pair.Upstream,
				Capability: capability,
			}
			if _, ok := coverage[cell.key()]; !ok {
				missing = append(missing, cell.key())
			}
		}
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("committed compatibility matrix has uncovered cells:\n%s", strings.Join(missing, "\n"))
	}
}

func TestE2E_CompatibilityMatrix_NoDuplicateCoverageEntries(t *testing.T) {
	seen := make(map[string]string, len(committedCompatibilityCoverage))
	for _, entry := range committedCompatibilityCoverage {
		key := entry.Cell.key()
		if prior, ok := seen[key]; ok {
			t.Fatalf("duplicate compatibility coverage for %s: %s and %s", key, prior, entry.TestName)
		}
		seen[key] = entry.TestName
	}
}

func TestE2E_CompatibilityMatrix_EvidenceNamesPresent(t *testing.T) {
	for _, entry := range committedCompatibilityCoverage {
		if entry.TestName == "" {
			t.Fatalf("compatibility cell %s has empty evidence test name", entry.Cell.key())
		}
		if !strings.HasPrefix(entry.TestName, "TestE2E_") {
			t.Fatalf("compatibility cell %s has invalid evidence test name %q", entry.Cell.key(), entry.TestName)
		}
	}
}

// TestE2E_CompatibilityMatrix_EvidenceTestsResolveToRealFunctions verifies
// that every TestName cited in committedCompatibilityCoverage actually
// exists as a top-level `func TestE2E_*(t *testing.T)` in this package's
// *_test.go files. Audit #96 found 3 phantom names (Anthropic native
// streaming_tools/json_mode/vision) that the old self-checks didn't
// catch because they only verified the TestName string was non-empty
// and started with "TestE2E_" — never that the named function existed.
//
// We parse the package source instead of using a runtime lookup because
// Go's testing package doesn't expose the registered test set in a
// portable way. Source parsing is the only honest signal.
func TestE2E_CompatibilityMatrix_EvidenceTestsResolveToRealFunctions(t *testing.T) {
	defined, err := collectTestFunctionNames(".")
	if err != nil {
		t.Fatalf("scan package test files: %v", err)
	}

	var missing []string
	for _, entry := range committedCompatibilityCoverage {
		if _, ok := defined[entry.TestName]; !ok {
			missing = append(missing, fmt.Sprintf("%s -> %s", entry.Cell.key(), entry.TestName))
		}
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("compatibility matrix cites %d phantom test name(s) — these don't exist in this package:\n%s",
			len(missing), strings.Join(missing, "\n"))
	}
}

// collectTestFunctionNames walks every *_test.go file in dir (non-recursive)
// and returns the set of top-level function names matching `Test*(t *testing.T)`.
// Returned set is used to validate that compatibility matrix evidence names
// correspond to functions that actually compile, not just string typos.
func collectTestFunctionNames(dir string) (map[string]struct{}, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make(map[string]struct{})
	fset := token.NewFileSet()
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, ent.Name())
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			if !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			// Signature: must take a single *testing.T parameter.
			if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
				continue
			}
			names[fn.Name.Name] = struct{}{}
		}
	}
	return names, nil
}

func TestE2E_CompatibilityMatrix_Subtests(t *testing.T) {
	index := make(map[string]string, len(committedCompatibilityCoverage))
	for _, entry := range committedCompatibilityCoverage {
		index[entry.Cell.key()] = entry.TestName
	}

	for _, pair := range committedCompatibilityPairs {
		for _, capability := range pair.Capabilities {
			cell := compatMatrixCell{
				Inbound:    pair.Inbound,
				Upstream:   pair.Upstream,
				Capability: capability,
			}
			name := fmt.Sprintf("%s/%s/%s", cell.Inbound, cell.Upstream, cell.Capability)
			evidence := index[cell.key()]
			t.Run(name, func(t *testing.T) {
				if evidence == "" {
					t.Fatalf("missing compatibility evidence for %s", cell.key())
				}
			})
		}
	}
}
