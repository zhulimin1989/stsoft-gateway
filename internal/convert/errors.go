package convert

import "errors"

// errNilStandardRequest is returned when a StandardToX function receives nil.
// Surfaced via the Err* identifier conventions used by the rest of the codebase.
var errNilStandardRequest = errors.New("convert: nil StandardRequest")
