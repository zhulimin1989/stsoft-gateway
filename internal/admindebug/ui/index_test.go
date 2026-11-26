package ui

import (
	"strings"
	"testing"
)

func TestProviderTableShowsProviderName(t *testing.T) {
	html := string(IndexHTML)
	mustContain(t, html, "<th>name</th>", "Providers table must include a name column")
	mustContain(t, html, `x-text="row.data.name || '-'"`, "Providers table name column must render ProviderInfo.name")
}

func TestProviderTableMatchesCurrentProviderSchema(t *testing.T) {
	html := string(IndexHTML)
	for _, want := range []string{
		"<th>protocol_bindings</th>",
		"<th>default_binding</th>",
		"<th>key_strategy</th>",
		"<th>revision</th>",
		"providerBindingLabels(row.data)",
		`x-text="row.data.default_protocol_binding || '-'"`,
		`x-text="row.data.key_strategy || '-'"`,
		`x-text="row.data.revision || '-'"`,
	} {
		mustContain(t, html, want, "Provider table must render current ProviderInfo fields")
	}
	for _, stale := range []string{
		"<th>api_types</th>",
		"startApiTypesInline(row)",
		"saveApiTypesInline",
		"editingApiTypesProviderID",
	} {
		mustNotContain(t, html, stale, "Provider table must not expose retired api_types hot-edit UI")
	}
}

func TestProviderInspectorMatchesCurrentProviderSchema(t *testing.T) {
	html := string(ProviderTabHTML)
	for _, want := range []string{
		"Provider Inspector — protocol_bindings",
		"<code>protocol_bindings</code>",
		`["default_protocol_binding", provider.default_protocol_binding]`,
		`["key_strategy", provider.key_strategy]`,
		`["revision", provider.revision]`,
		"renderBinding",
		"provider.protocol_bindings",
	} {
		mustContain(t, html, want, "Provider inspector must display current ProviderInfo fields")
	}
	for _, stale := range []string{
		"api_types",
		"api_types hot-swap",
		`id="api-types"`,
		"putApiTypes",
		`/api-types`,
	} {
		mustNotContain(t, html, stale, "Provider inspector must not expose retired api_types editor")
	}
}

func mustContain(t *testing.T, haystack, needle, msg string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Fatalf("%s: missing %q", msg, needle)
	}
}

func mustNotContain(t *testing.T, haystack, needle, msg string) {
	t.Helper()
	if strings.Contains(haystack, needle) {
		t.Fatalf("%s: found %q", msg, needle)
	}
}
