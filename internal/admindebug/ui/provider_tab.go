package ui

import _ "embed"

// ProviderTabHTML is the standalone /admindebug/ui/provider inspector page —
// kept in its own file (and embedded separately) so the whole debug page
// (handler + page) can be removed by deleting:
//
//	internal/admindebug/handlers_providers.go
//	internal/admindebug/handlers_providers_test.go
//	internal/admindebug/ui/provider_tab.html
//	internal/admindebug/ui/provider_tab.go
//
// plus the two route registrations + the link from index.html. No
// cross-file coupling to the main IndexHTML payload — the page bundles
// its own minimal CSS and JS.
//
//go:embed provider_tab.html
var ProviderTabHTML []byte
