package main

import "github.com/tokenplatform/gateway/internal/ingress"

// init opens the readiness gate by default for all unit tests in this
// package. See internal/ingress/readiness_testmain_test.go for the
// equivalent / matching helper in the ingress package.
func init() {
	ingress.MarkReady()
}
