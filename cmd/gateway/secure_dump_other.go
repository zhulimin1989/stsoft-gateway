//go:build !linux

package main

// disableCoreDump is a no-op on non-Linux platforms. Mac dev
// environments don't carry the same fleet-wide secret-exposure risk
// production Linux pods do.
func disableCoreDump() {}
