// Package convert holds protocol transformation functions for the request
// path. Each function is pure: input is a StandardRequest plus options,
// output is provider-format JSON bytes. No IO, no logging, no context.
//
// HTTP request building (URL, headers, auth) lives in the upstream adapter
// layer. This package only handles body shape and field mapping.
package convert
