//go:build linux

package main

import (
	"log/slog"

	"golang.org/x/sys/unix"
)

// disableCoreDump suppresses process core dumps on Linux.
//
// Why: decrypted upstream API keys (OpenAI / Anthropic / ...) live as
// plaintext in process memory inside model.PoolKey. A core file written
// on SIGSEGV / panic exposes all of them at once to anyone with disk
// read access. PR_SET_DUMPABLE=0 tells the kernel to refuse core dumps
// and disables ptrace attachment for non-root.
//
// Tradeoff: when something inside the gateway panics in production,
// we lose the postmortem core. Crash diagnostics now have to come from
// the structured slog stream (which redacts secrets) and stack traces
// in the panic recovery path — not from a memory image. That tradeoff
// is correct: leaking vendor API keys is an immediate financial /
// trust incident; losing a core file just makes one bug harder to
// diagnose.
//
// Skipped on non-Linux builds (Mac dev environments) via build tag.
func disableCoreDump() {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		slog.Warn("PR_SET_DUMPABLE failed; core dumps may expose plaintext keys", "error", err)
		return
	}
	slog.Info("core dump disabled via PR_SET_DUMPABLE=0")
}
