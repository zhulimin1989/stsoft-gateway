// Package ui ships the single-page debug console HTML embedded into the
// gateway binary via go:embed. Loaded by admindebug.handleUI and served
// at /admindebug/ui on the business port.
package ui

import _ "embed"

//go:embed index.html
var IndexHTML []byte
