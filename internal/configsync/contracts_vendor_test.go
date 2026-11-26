package configsync

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

type vendoredContractCase struct {
	Name          string
	File          string
	TypeName      string
	NewValue      func() any
	RequiredPaths []string
	IgnoredPaths  map[string]string
}

type capabilityAxisContract struct {
	CapabilityProfiles []string `json:"capability_profiles"`
	CapabilityFeatures []string `json:"capability_features"`
	CapabilityParams   []string `json:"capability_params"`
}

type capabilityAxesFreezeBaseline struct {
	SchemaVersion      int      `json:"schema_version"`
	Source             string   `json:"source"`
	ArchitectureReview string   `json:"architecture_review"`
	CapabilityProfiles []string `json:"capability_profiles"`
	CapabilityFeatures []string `json:"capability_features"`
	CapabilityParams   []string `json:"capability_params"`
}

type frozenCapabilityAxes struct {
	CapabilityFeatures []string `json:"capability_features"`
	CapabilityParams   []string `json:"capability_params"`
	CapabilityProfiles []string `json:"capability_profiles"`
}

func TestVendoredContractVersionPin(t *testing.T) {
	root := vendoredContractsRoot(t)

	pin := readTrimmedFile(t, filepath.Join(root, "CONTRACTS_VERSION"))
	sourceVersion := readTrimmedFile(t, filepath.Join(root, "VERSION"))
	if pin != sourceVersion {
		t.Fatalf("contracts vendor version drift: CONTRACTS_VERSION=%q source VERSION=%q; sync contracts-vendor from publisher and update the pin", pin, sourceVersion)
	}
	if pin != "2.8.0" {
		t.Fatalf("CONTRACTS_VERSION=%q, want publisher-contracts package version 2.8.0", pin)
	}

	source := readTrimmedFile(t, filepath.Join(root, "SOURCE"))
	for _, want := range []string{
		"publisher_commit=1fb548701081826fb5a8e793cc18c019eadd83cf",
		"publisher_source=test",
		"contracts_version=2.8.0",
	} {
		if !strings.Contains(source, want) {
			t.Fatalf("contracts-vendor/SOURCE missing %q:\n%s", want, source)
		}
	}
	t.Logf("PASS contracts version pin: CONTRACTS_VERSION=%s source_commit=1fb5487 source=publisher/test", pin)
}

// TestVendoredContractImageGenerationLockstep locks the image_generation
// capability into the vendored publisher contract: the gateway logical source
// (internal/bindingspec) already expresses capability=image_generation with
// request_contract=image_generations on /images/generations, and the vendored
// materialized contract must carry the same three entries (ADR-0013 section 3:
// new orthogonal capability value, not a new admission axis).
func TestVendoredContractImageGenerationLockstep(t *testing.T) {
	root := vendoredContractsRoot(t)

	var contract struct {
		Capabilities     []string `json:"capabilities"`
		RequestContracts []string `json:"request_contracts"`
		RuntimeEndpoints []struct {
			OutboundProtocol string `json:"outbound_protocol"`
			Capability       string `json:"capability"`
			RequestContract  string `json:"request_contract"`
			PathTemplate     string `json:"path_template"`
		} `json:"runtime_endpoints"`
	}
	raw := readFile(t, filepath.Join(root, "runtime", "protocol_bindings_contract.json"))
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatalf("unmarshal vendored protocol bindings contract: %v", err)
	}

	if !slices.Contains(contract.Capabilities, "image_generation") {
		t.Fatalf("vendored contract capabilities missing image_generation: %v", contract.Capabilities)
	}
	if !slices.Contains(contract.RequestContracts, "image_generations") {
		t.Fatalf("vendored contract request_contracts missing image_generations: %v", contract.RequestContracts)
	}
	for _, endpoint := range contract.RuntimeEndpoints {
		if endpoint.OutboundProtocol == "openai" &&
			endpoint.Capability == "image_generation" &&
			endpoint.RequestContract == "image_generations" &&
			endpoint.PathTemplate == "/images/generations" {
			return
		}
	}
	t.Fatal("vendored contract runtime_endpoints missing {openai,image_generation,image_generations} -> /images/generations")
}

// TestVendoredContractArkVideoGenerationLockstep locks the ADR-0017 video
// subsystem groundwork into the vendored publisher contract: the gateway
// logical source (internal/bindingspec) expresses the independent ark wire
// protocol (inbound + outbound), capability=video_generation and
// request_contract=ark_video_task_create on /contents/generations/tasks, and
// the vendored materialized contract must carry the same entries (new
// orthogonal capability value, not a new admission axis — ADR-0013 section 3
// reasoning applies).
func TestVendoredContractArkVideoGenerationLockstep(t *testing.T) {
	root := vendoredContractsRoot(t)

	var contract struct {
		InboundProtocols  []string `json:"inbound_protocols"`
		OutboundProtocols []string `json:"outbound_protocols"`
		Capabilities      []string `json:"capabilities"`
		RequestContracts  []string `json:"request_contracts"`
		RuntimeEndpoints  []struct {
			OutboundProtocol string `json:"outbound_protocol"`
			Capability       string `json:"capability"`
			RequestContract  string `json:"request_contract"`
			PathTemplate     string `json:"path_template"`
		} `json:"runtime_endpoints"`
	}
	raw := readFile(t, filepath.Join(root, "runtime", "protocol_bindings_contract.json"))
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatalf("unmarshal vendored protocol bindings contract: %v", err)
	}

	if !slices.Contains(contract.InboundProtocols, "ark") {
		t.Fatalf("vendored contract inbound_protocols missing ark: %v", contract.InboundProtocols)
	}
	if !slices.Contains(contract.OutboundProtocols, "ark") {
		t.Fatalf("vendored contract outbound_protocols missing ark: %v", contract.OutboundProtocols)
	}
	if !slices.Contains(contract.Capabilities, "video_generation") {
		t.Fatalf("vendored contract capabilities missing video_generation: %v", contract.Capabilities)
	}
	if !slices.Contains(contract.RequestContracts, "ark_video_task_create") {
		t.Fatalf("vendored contract request_contracts missing ark_video_task_create: %v", contract.RequestContracts)
	}
	for _, endpoint := range contract.RuntimeEndpoints {
		if endpoint.OutboundProtocol == "ark" &&
			endpoint.Capability == "video_generation" &&
			endpoint.RequestContract == "ark_video_task_create" &&
			endpoint.PathTemplate == "/contents/generations/tasks" {
			return
		}
	}
	t.Fatal("vendored contract runtime_endpoints missing {ark,video_generation,ark_video_task_create} -> /contents/generations/tasks")
}

func TestVendoredRuntimeSchemasPresent(t *testing.T) {
	root := vendoredContractsRoot(t)

	for _, file := range []string{
		"runtime/key_meta.schema.json",
		"runtime/key_pool.schema.json",
		"runtime/platform_config.schema.json",
		"runtime/product_route_graph.schema.json",
		"runtime/product_runtime_policy.schema.json",
		"runtime/protocol_bindings_contract.json",
		"runtime/provider_info.schema.json",
		"runtime/route_config.schema.json",
	} {
		raw := readFile(t, filepath.Join(root, file))
		if !json.Valid(raw) {
			t.Fatalf("%s is not valid JSON", file)
		}
		t.Logf("PASS schema present: %s bytes=%d", file, len(raw))
	}
}

func TestVendoredProtocolBindingCapabilityAxesFrozen(t *testing.T) {
	root := vendoredContractsRoot(t)
	contract := loadCapabilityAxisContract(t, filepath.Join(root, "runtime", "protocol_bindings_contract.json"))
	baseline := loadCapabilityAxesFreezeBaseline(t, filepath.Join(root, "freeze", "capability_axes_baseline.json"))

	assertCapabilityAxesReviewMarker(t, baseline)
	assertSameStringSet(t, "frozen capability_profiles", contract.CapabilityProfiles, baseline.CapabilityProfiles)
	assertSameStringSet(t, "frozen capability_features", contract.CapabilityFeatures, baseline.CapabilityFeatures)
	assertSameStringSet(t, "frozen capability_params", contract.CapabilityParams, baseline.CapabilityParams)
}

func TestVendoredGoldenRoundTrip(t *testing.T) {
	for _, tc := range vendoredRuntimeGoldenCases() {
		t.Run(tc.Name, func(t *testing.T) {
			root := vendoredContractsRoot(t)
			raw := readFile(t, filepath.Join(root, "golden", tc.File))

			var original any
			if err := json.Unmarshal(raw, &original); err != nil {
				t.Fatalf("unmarshal original golden %s: %v", tc.File, err)
			}

			value := tc.NewValue()
			if err := json.Unmarshal(raw, value); err != nil {
				t.Fatalf("unmarshal %s into %s: %v", tc.File, tc.TypeName, err)
			}

			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatalf("marshal %s from %s: %v", tc.TypeName, tc.File, err)
			}

			var roundTripped any
			if err := json.Unmarshal(encoded, &roundTripped); err != nil {
				t.Fatalf("unmarshal round-tripped %s: %v", tc.File, err)
			}

			stats := compareGoldenFields(t, "$", original, roundTripped, tc.IgnoredPaths)
			for _, path := range tc.RequiredPaths {
				if !jsonPathExists(roundTripped, path) {
					t.Fatalf("%s missing required path after round-trip: %s", tc.File, path)
				}
			}

			t.Logf("PASS %s -> %s -> JSON: checked_fields=%d default_elided_fields=%d ignored_publisher_only_fields=%d required_paths=%s",
				tc.File, tc.TypeName, stats.Checked, stats.DefaultElided, stats.Ignored, strings.Join(tc.RequiredPaths, ","))
		})
	}
}

func vendoredRuntimeGoldenCases() []vendoredContractCase {
	keyMetaIgnored := map[string]string{
		"$.allowance_bindings": "publisher compatibility field; gateway admission consumes resource_bindings/policies",
		"$.key_hash":           "Redis hash field is the lookup key; gateway value struct does not duplicate it",
		"$.revision":           "publisher write generation is not consumed on key auth hot path",
	}

	return []vendoredContractCase{
		{
			Name:     "provider_info_pc_101",
			File:     "provider_info.pc_101.json",
			TypeName: "configsync.ProviderInfo",
			NewValue: func() any { return &ProviderInfo{} },
			RequiredPaths: []string{
				"$.id",
				"$.provider_profile",
				"$.owned_by",
				"$.protocol_bindings[0].accepts[0].request_contract",
				"$.protocol_bindings[0].supported_params[0]",
				"$.default_protocol_binding",
			},
		},
		{
			Name:     "provider_info_pc_102",
			File:     "provider_info.pc_102.json",
			TypeName: "configsync.ProviderInfo",
			NewValue: func() any { return &ProviderInfo{} },
			RequiredPaths: []string{
				"$.id",
				"$.provider_profile",
				"$.owned_by",
				"$.protocol_bindings[0].accepts[0].models[0]",
				"$.default_protocol_binding",
			},
		},
		{
			Name:     "route_config_kimi_k2_6",
			File:     "route_config.kimi_k2_6.json",
			TypeName: "configsync.RouteConfig",
			NewValue: func() any { return &RouteConfig{} },
			RequiredPaths: []string{
				"$.model_id",
				"$.providers[0].provider_id",
				"$.providers[0].protocol_strategy_override",
				"$.providers[1].capabilities[0]",
				"$.default_policy.required_capabilities[0]",
			},
		},
		{
			Name:     "key_pool_pc_101",
			File:     "key_pool.pc_101.json",
			TypeName: "configsync.KeyPoolConfig",
			NewValue: func() any { return &KeyPoolConfig{} },
			RequiredPaths: []string{
				"$.meta.provider_id",
				"$.entries[0].key_id",
				"$.entries[0].ciphertext",
				"$.entries[0].allowed_models[0]",
			},
		},
		{
			Name:     "key_pool_pc_102",
			File:     "key_pool.pc_102.json",
			TypeName: "configsync.KeyPoolConfig",
			NewValue: func() any { return &KeyPoolConfig{} },
			RequiredPaths: []string{
				"$.meta.provider_id",
				"$.entries[0].key_id",
				"$.entries[0].rpm_limit",
				"$.entries[0].allowed_models[0]",
			},
		},
		{
			Name:         "key_meta_coding_client",
			File:         "key_meta.coding_client.json",
			TypeName:     "model.KeyMeta",
			NewValue:     func() any { return &model.KeyMeta{} },
			IgnoredPaths: keyMetaIgnored,
			RequiredPaths: []string{
				"$.key_id",
				"$.scope_attrs.tenant_id",
				"$.policies[0].policy_id",
				"$.policies[1].meta.channel_status",
				"$.resource_bindings[0].source_policy_id",
				"$.max_tokens_per_call",
			},
		},
		{
			Name:         "key_meta_dedicated_upstream",
			File:         "key_meta.dedicated_upstream.json",
			TypeName:     "model.KeyMeta",
			NewValue:     func() any { return &model.KeyMeta{} },
			IgnoredPaths: keyMetaIgnored,
			RequiredPaths: []string{
				"$.key_id",
				"$.scope_attrs.tenant_id",
				"$.dedicated_upstream.upstream_key_id",
				"$.dedicated_upstream.ciphertext",
				"$.dedicated_upstream.ciphertext_version",
				"$.dedicated_upstream.ciphertext_sha256",
				"$.dedicated_upstream.kms_key_id",
				"$.dedicated_upstream.expires_at",
				"$.dedicated_upstream.fallback_allowed",
				"$.dedicated_upstream.updated_at",
				"$.dedicated_upstream.endpoints[0].client_protocol",
				"$.dedicated_upstream.endpoints[0].provider_id",
				"$.dedicated_upstream.endpoints[0].protocol_strategy",
				"$.dedicated_upstream.endpoints[1].client_protocol",
				"$.dedicated_upstream.endpoints[1].provider_id",
				"$.max_tokens_per_call",
			},
		},
		{
			Name:     "product_route_graph_channelized_shared_key",
			File:     "product_route_graph.channelized_shared_key.json",
			TypeName: "configsync.ProductRouteGraph",
			NewValue: func() any { return &ProductRouteGraph{} },
			RequiredPaths: []string{
				"$.default_target.target_type",
				"$.groups[0].members[0].product_channel_id",
				"$.product_channels[1].status",
				"$.assignments[0].mode",
				"$.assignments[1].target_id",
			},
		},
		{
			Name:     "product_runtime_policy_prod_coding",
			File:     "product_runtime_policy.prod_coding.json",
			TypeName: "configsync.ProductRuntimePolicy",
			NewValue: func() any { return &ProductRuntimePolicy{} },
			RequiredPaths: []string{
				"$.product_id",
				"$.protocol_strategy",
				"$.route_graph_required",
				"$.route_graph.default_target.target_id",
				"$.route_graph.product_channels[1].status",
				"$.route_graph.assignments[0].mode",
			},
		},
	}
}

type goldenCompareStats struct {
	Checked       int
	Ignored       int
	DefaultElided int
}

func compareGoldenFields(t *testing.T, path string, original, roundTripped any, ignored map[string]string) goldenCompareStats {
	t.Helper()

	if reason, ok := ignored[path]; ok {
		t.Logf("IGNORED %s: %s", path, reason)
		return goldenCompareStats{Ignored: 1}
	}

	switch want := original.(type) {
	case map[string]any:
		got, ok := roundTripped.(map[string]any)
		if !ok {
			t.Fatalf("%s changed from object to %T", path, roundTripped)
		}
		var stats goldenCompareStats
		keys := make([]string, 0, len(want))
		for key := range want {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			childPath := path + "." + key
			gotValue, ok := got[key]
			if !ok {
				if reason, ignored := ignored[childPath]; ignored {
					t.Logf("IGNORED %s: %s", childPath, reason)
					stats.Ignored++
					continue
				}
				if isJSONEmptyValue(want[key]) {
					t.Logf("DEFAULT-ELIDED %s: publisher emitted empty value; gateway omitempty marshaled it absent", childPath)
					stats.DefaultElided++
					continue
				}
				t.Fatalf("%s dropped by gateway Go type during round-trip", childPath)
			}
			child := compareGoldenFields(t, childPath, want[key], gotValue, ignored)
			stats.Checked += child.Checked
			stats.Ignored += child.Ignored
			stats.DefaultElided += child.DefaultElided
		}
		return stats
	case []any:
		got, ok := roundTripped.([]any)
		if !ok {
			t.Fatalf("%s changed from array to %T", path, roundTripped)
		}
		if len(got) != len(want) {
			t.Fatalf("%s length changed: got %d want %d", path, len(got), len(want))
		}
		var stats goldenCompareStats
		for i := range want {
			child := compareGoldenFields(t, fmt.Sprintf("%s[%d]", path, i), want[i], got[i], ignored)
			stats.Checked += child.Checked
			stats.Ignored += child.Ignored
			stats.DefaultElided += child.DefaultElided
		}
		return stats
	default:
		if !reflect.DeepEqual(original, roundTripped) {
			t.Fatalf("%s changed during round-trip: got %#v want %#v", path, roundTripped, original)
		}
		return goldenCompareStats{Checked: 1}
	}
}

func isJSONEmptyValue(v any) bool {
	switch x := v.(type) {
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	case string:
		return x == ""
	case nil:
		return true
	case bool:
		return !x
	default:
		return false
	}
}

func jsonPathExists(value any, path string) bool {
	if path == "$" {
		return true
	}
	if !strings.HasPrefix(path, "$.") {
		return false
	}
	current := value
	for _, token := range strings.Split(strings.TrimPrefix(path, "$."), ".") {
		name, index, hasIndex := parsePathToken(token)
		obj, ok := current.(map[string]any)
		if !ok {
			return false
		}
		current, ok = obj[name]
		if !ok {
			return false
		}
		if hasIndex {
			arr, ok := current.([]any)
			if !ok || index < 0 || index >= len(arr) {
				return false
			}
			current = arr[index]
		}
	}
	return true
}

func parsePathToken(token string) (name string, index int, hasIndex bool) {
	open := strings.IndexByte(token, '[')
	if open < 0 {
		return token, 0, false
	}
	close := strings.IndexByte(token[open:], ']')
	if close < 0 {
		return token, 0, false
	}
	close += open
	var parsed int
	_, _ = fmt.Sscanf(token[open+1:close], "%d", &parsed)
	return token[:open], parsed, true
}

func loadCapabilityAxisContract(t *testing.T, path string) capabilityAxisContract {
	t.Helper()
	var contract capabilityAxisContract
	if err := json.Unmarshal(readFile(t, path), &contract); err != nil {
		t.Fatalf("unmarshal protocol bindings capability axes %s: %v", path, err)
	}
	return contract
}

func loadCapabilityAxesFreezeBaseline(t *testing.T, path string) capabilityAxesFreezeBaseline {
	t.Helper()
	var baseline capabilityAxesFreezeBaseline
	if err := json.Unmarshal(readFile(t, path), &baseline); err != nil {
		t.Fatalf("unmarshal capability axes freeze baseline %s: %v", path, err)
	}
	if baseline.SchemaVersion != 1 {
		t.Fatalf("capability axes freeze baseline schema_version=%d, want 1", baseline.SchemaVersion)
	}
	return baseline
}

func assertCapabilityAxesReviewMarker(t *testing.T, baseline capabilityAxesFreezeBaseline) {
	t.Helper()
	if !strings.Contains(baseline.ArchitectureReview, "ARCH-REVIEW-APPROVED") {
		t.Fatalf("capability axes baseline must carry ARCH-REVIEW-APPROVED marker; got %q", baseline.ArchitectureReview)
	}
	wantHash := capabilityAxesHash(t, baseline)
	if !strings.Contains(baseline.ArchitectureReview, "sha256:"+wantHash) {
		t.Fatalf("capability axes baseline review marker must include sha256:%s; got %q", wantHash, baseline.ArchitectureReview)
	}
}

func capabilityAxesHash(t *testing.T, baseline capabilityAxesFreezeBaseline) string {
	t.Helper()
	payload, err := json.Marshal(frozenCapabilityAxes{
		CapabilityFeatures: sortedStringCopy(baseline.CapabilityFeatures),
		CapabilityParams:   sortedStringCopy(baseline.CapabilityParams),
		CapabilityProfiles: sortedStringCopy(baseline.CapabilityProfiles),
	})
	if err != nil {
		t.Fatalf("marshal capability axes baseline for hash: %v", err)
	}
	sum := sha256.Sum256(payload)
	return fmt.Sprintf("%x", sum)
}

func assertSameStringSet(t *testing.T, name string, got, want []string) {
	t.Helper()
	got = sortedStringCopy(got)
	want = sortedStringCopy(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s mismatch:\n got=%v\nwant=%v", name, got, want)
	}
}

func sortedStringCopy(values []string) []string {
	out := append([]string(nil), values...)
	slices.Sort(out)
	return out
}

func vendoredContractsRoot(t *testing.T) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve current test file")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "contracts-vendor"))
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		t.Fatalf("contracts-vendor not found at %s; sync publisher contracts before running the gateway contract gate", root)
	}
	return root
}

func readTrimmedFile(t *testing.T, path string) string {
	t.Helper()
	return string(bytes.TrimSpace(readFile(t, path)))
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}
