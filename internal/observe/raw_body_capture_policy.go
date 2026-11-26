package observe

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// DisabledRawBodyCapturePolicy is stamped onto request contexts when the total
// raw-body gate is closed. The emitters treat nil as permissive for older unit
// tests, so the ingress layer uses this explicit no-op policy when it wants to
// hard-disable capture under the total gate.
type DisabledRawBodyCapturePolicy struct{}

func (DisabledRawBodyCapturePolicy) ShouldCapture(model.RawBodyCaptureKind, *model.RequestContext, string, int) bool {
	return false
}

func (DisabledRawBodyCapturePolicy) GuaranteedCapture(model.RawBodyCaptureKind, *model.RequestContext, string, int) bool {
	return false
}

func (DisabledRawBodyCapturePolicy) CapturePolicyID() string { return "" }
func (DisabledRawBodyCapturePolicy) RetentionClass() string  { return "" }
func (DisabledRawBodyCapturePolicy) TenantLabelKey() string  { return "" }

// RuntimeRawBodyCapturePolicy is the compiled, hot-path form of
// infra.RawBodyCapturePolicy. It stores normalized filters and membership sets
// so ShouldCapture stays allocation-free.
type RuntimeRawBodyCapturePolicy struct {
	captureClientRequest    bool
	captureUpstreamRequest  bool
	captureUpstreamResponse bool
	captureClientResponse   bool
	sampleRatePermille      int
	captureSuccess          bool
	captureFailures         bool
	captureErrorsOnly       bool
	includePaths            []string
	excludePaths            []string
	tenantLabelKey          string
	tenantAllowlist         map[string]struct{}
	tenantDenylist          map[string]struct{}
	guaranteedTenants       map[string]struct{}
	guaranteedProducts      map[string]struct{}
	policyID                string
	retentionClass          string
}

// NewRuntimeRawBodyCapturePolicy compiles the YAML/config form into a
// request-context-friendly runtime policy.
func NewRuntimeRawBodyCapturePolicy(cfg infra.RawBodyCapturePolicy) *RuntimeRawBodyCapturePolicy {
	cfg.ApplyDefaults()
	p := &RuntimeRawBodyCapturePolicy{
		captureClientRequest:    cfg.CaptureClientRequest,
		captureUpstreamRequest:  cfg.CaptureUpstreamRequest,
		captureUpstreamResponse: cfg.CaptureUpstreamResponse,
		captureClientResponse:   cfg.CaptureClientResponse,
		sampleRatePermille:      clampPermille(cfg.SampleRatePermille),
		captureSuccess:          cfg.CaptureSuccess,
		captureFailures:         cfg.CaptureFailures,
		captureErrorsOnly:       cfg.CaptureErrorsOnly,
		includePaths:            normalizeStringList(cfg.IncludePaths),
		excludePaths:            normalizeStringList(cfg.ExcludePaths),
		tenantLabelKey:          strings.TrimSpace(cfg.TenantLabelKey),
		tenantAllowlist:         buildSet(cfg.TenantAllowlist),
		tenantDenylist:          buildSet(cfg.TenantDenylist),
		guaranteedTenants:       buildSet(cfg.GuaranteedCaptureTenants),
		guaranteedProducts:      buildSet(cfg.GuaranteedCaptureProducts),
		retentionClass:          strings.TrimSpace(cfg.RetentionClass),
	}
	p.policyID = runtimeRawBodyCapturePolicyID(cfg, p.includePaths, p.excludePaths, p.tenantAllowlist, p.tenantDenylist, p.guaranteedTenants, p.guaranteedProducts)
	return p
}

func clampPermille(v int) int {
	switch {
	case v < 0:
		return 0
	case v > 1000:
		return 1000
	default:
		return v
	}
}

func normalizeStringList(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func buildSet(values []string) map[string]struct{} {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		out[v] = struct{}{}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func runtimeRawBodyCapturePolicyID(cfg infra.RawBodyCapturePolicy, includePaths, excludePaths []string, tenantAllowlist, tenantDenylist, guaranteedTenants, guaranteedProducts map[string]struct{}) string {
	parts := []string{
		fmt.Sprintf("client_request=%t", cfg.CaptureClientRequest),
		fmt.Sprintf("upstream_request=%t", cfg.CaptureUpstreamRequest),
		fmt.Sprintf("upstream_response=%t", cfg.CaptureUpstreamResponse),
		fmt.Sprintf("client_response=%t", cfg.CaptureClientResponse),
		fmt.Sprintf("sample_rate=%d", clampPermille(cfg.SampleRatePermille)),
		fmt.Sprintf("capture_success=%t", cfg.CaptureSuccess),
		fmt.Sprintf("capture_failures=%t", cfg.CaptureFailures),
		fmt.Sprintf("capture_errors_only=%t", cfg.CaptureErrorsOnly),
		fmt.Sprintf("tenant_label_key=%s", strings.TrimSpace(cfg.TenantLabelKey)),
		fmt.Sprintf("retention_class=%s", strings.TrimSpace(cfg.RetentionClass)),
		"include_paths=" + strings.Join(includePaths, ","),
		"exclude_paths=" + strings.Join(excludePaths, ","),
		"tenant_allowlist=" + joinSetKeys(tenantAllowlist),
		"tenant_denylist=" + joinSetKeys(tenantDenylist),
		"guaranteed_tenants=" + joinSetKeys(guaranteedTenants),
		"guaranteed_products=" + joinSetKeys(guaranteedProducts),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return "rbcp_" + hex.EncodeToString(sum[:8])
}

func joinSetKeys(set map[string]struct{}) string {
	if len(set) == 0 {
		return ""
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func (p *RuntimeRawBodyCapturePolicy) ShouldCapture(kind model.RawBodyCaptureKind, rc *model.RequestContext, path string, status int) bool {
	if p == nil || rc == nil {
		return false
	}
	if p.GuaranteedCapture(kind, rc, path, status) {
		return true
	}
	if !p.kindEnabled(kind) {
		return false
	}
	if !p.statusAllowed(status) {
		return false
	}
	if !p.pathAllowed(path) {
		return false
	}
	if !p.tenantAllowed(rc) {
		return false
	}
	if p.sampleRatePermille >= 1000 {
		return true
	}
	if p.sampleRatePermille <= 0 {
		return false
	}
	return deterministicSample(rc.RequestID, p.sampleRatePermille)
}

func (p *RuntimeRawBodyCapturePolicy) GuaranteedCapture(_ model.RawBodyCaptureKind, rc *model.RequestContext, _ string, _ int) bool {
	if p == nil || rc == nil {
		return false
	}
	if matchesSet(p.guaranteedTenants, rc.ScopeAttrs, p.tenantLabelKey) {
		return true
	}
	product := strings.TrimSpace(rc.ProductID)
	if product == "" && rc.ScopeAttrs != nil {
		product = strings.TrimSpace(rc.ScopeAttrs["product_id"])
	}
	if product == "" || len(p.guaranteedProducts) == 0 {
		return false
	}
	_, ok := p.guaranteedProducts[product]
	return ok
}

func (p *RuntimeRawBodyCapturePolicy) CapturePolicyID() string {
	if p == nil {
		return ""
	}
	return p.policyID
}

func (p *RuntimeRawBodyCapturePolicy) RetentionClass() string {
	if p == nil {
		return ""
	}
	return p.retentionClass
}

func (p *RuntimeRawBodyCapturePolicy) TenantLabelKey() string {
	if p == nil {
		return ""
	}
	return p.tenantLabelKey
}

func (p *RuntimeRawBodyCapturePolicy) kindEnabled(kind model.RawBodyCaptureKind) bool {
	switch kind {
	case model.RawBodyCaptureClientRequest:
		return p.captureClientRequest
	case model.RawBodyCaptureUpstreamRequest:
		return p.captureUpstreamRequest
	case model.RawBodyCaptureUpstreamResponse:
		return p.captureUpstreamResponse
	case model.RawBodyCaptureClientResponse:
		return p.captureClientResponse
	default:
		return false
	}
}

func (p *RuntimeRawBodyCapturePolicy) statusAllowed(status int) bool {
	if p.captureErrorsOnly {
		return status >= 400
	}
	switch {
	case status == 0:
		return p.captureSuccess || p.captureFailures
	case status >= 400:
		return p.captureFailures
	default:
		return p.captureSuccess
	}
}

func (p *RuntimeRawBodyCapturePolicy) pathAllowed(path string) bool {
	if len(p.includePaths) > 0 && !matchesAnyPath(path, p.includePaths) {
		return false
	}
	if len(p.excludePaths) > 0 && matchesAnyPath(path, p.excludePaths) {
		return false
	}
	return true
}

func (p *RuntimeRawBodyCapturePolicy) tenantAllowed(rc *model.RequestContext) bool {
	if p.tenantLabelKey == "" {
		return true
	}
	value := ""
	if rc != nil && len(rc.ScopeAttrs) > 0 {
		value = strings.TrimSpace(rc.ScopeAttrs[p.tenantLabelKey])
	}
	if len(p.tenantAllowlist) > 0 {
		if value == "" {
			return false
		}
		if _, ok := p.tenantAllowlist[value]; !ok {
			return false
		}
	}
	if value != "" {
		if _, ok := p.tenantDenylist[value]; ok {
			return false
		}
	}
	return true
}

func matchesSet(set map[string]struct{}, scope map[string]string, key string) bool {
	if len(set) == 0 || len(scope) == 0 || key == "" {
		return false
	}
	value := strings.TrimSpace(scope[key])
	if value == "" {
		return false
	}
	_, ok := set[value]
	return ok
}

func matchesAnyPath(path string, filters []string) bool {
	if path == "" || len(filters) == 0 {
		return false
	}
	for _, filter := range filters {
		if pathMatchesFilter(path, filter) {
			return true
		}
	}
	return false
}

func pathMatchesFilter(path, filter string) bool {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return false
	}
	if filter == "/" {
		return strings.HasPrefix(path, "/")
	}
	filter = strings.TrimRight(filter, "/")
	if filter == "" {
		return false
	}
	if path == filter {
		return true
	}
	return strings.HasPrefix(path, filter+"/")
}

func deterministicSample(requestID string, sampleRatePermille int) bool {
	if sampleRatePermille >= 1000 {
		return true
	}
	if sampleRatePermille <= 0 {
		return false
	}
	var h uint64 = 1469598103934665603
	for i := 0; i < len(requestID); i++ {
		h ^= uint64(requestID[i])
		h *= 1099511628211
	}
	return int(h%1000) < sampleRatePermille
}
