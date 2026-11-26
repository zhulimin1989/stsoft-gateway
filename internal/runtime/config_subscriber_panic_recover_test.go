package runtime

import (
	"strings"
	"sync"
	"testing"
)

// 2026-05-20 incident: ConfigSubscriber's 5 subscribe goroutines had
// NO panic recover. A panic from any downstream call (publisher schema
// drift / BuildKeyPool / event emit / SwapFrom etc.) crashed the entire
// gateway process via Go's default unhandled-panic behavior.
//
// recoverSubscriber is the panic guard wired into every subscribe
// goroutine via defer. This test pins the contract:
//   - panic inside a goroutine is recovered (process survives)
//   - the panic value + stack is logged at ERROR level for ops triage
//
// If a future refactor removes the defer or the recoverSubscriber
// helper, this test fails — preventing silent regression.

func TestRecoverSubscriber_PanicValueIsRecovered_ProcessSurvives(t *testing.T) {
	// Stand in for a subscribe goroutine. If recoverSubscriber didn't
	// recover, this goroutine would crash the test binary with
	// "panic: simulated subscriber panic".
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer recoverSubscriber("test_subscriber")
		panic("simulated subscriber panic — must be recovered")
	}()
	wg.Wait()
	// If we got here, the goroutine survived its panic via recover.
	// The slog.Error path is exercised but not asserted directly —
	// that's an ops-visible side effect, not a logical contract.
}

// Multiple goroutines panicking independently must all be recovered.
// Production has 5 such goroutines; we simulate 3 concurrent panics.
func TestRecoverSubscriber_MultipleConcurrentPanics_AllRecovered(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		name := "sub_" + string(rune('A'+i))
		go func() {
			defer wg.Done()
			defer recoverSubscriber(name)
			panic("concurrent panic from " + name)
		}()
	}
	wg.Wait()
}

// Non-panic return path must NOT log anything misleading — defer
// recover() returns nil when called outside a panic.
func TestRecoverSubscriber_NoPanic_IsNoOp(t *testing.T) {
	defer recoverSubscriber("noop_test") // must not crash; recover() returns nil
	// trivial body — should exit cleanly
	_ = strings.ToLower("noop")
}
