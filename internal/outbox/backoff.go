package outbox

import "time"

// DefaultMaxAttempts is the hard cap from the reliability design. After
// this many failed attempts the row is parked as dead_letter and surfaces
// via gw_outbox_dead_letter_total (PAGE).
const DefaultMaxAttempts = 12

// DefaultBackoff returns the next attempt delay given the number of
// attempts already made (1-indexed: attemptsMade=1 → first retry wait).
// Schedule mirrors docs/2026-05-14-gateway-event-reliability-and-dr-design.md §2.2.
// Returns 0 when attemptsMade >= DefaultMaxAttempts — caller should
// promote the row to dead_letter instead of rescheduling.
func DefaultBackoff(attemptsMade int) time.Duration {
	switch {
	case attemptsMade < 1:
		return 1 * time.Second
	case attemptsMade == 1:
		return 1 * time.Second
	case attemptsMade == 2:
		return 5 * time.Second
	case attemptsMade == 3:
		return 30 * time.Second
	case attemptsMade == 4:
		return 1 * time.Minute
	case attemptsMade == 5:
		return 2 * time.Minute
	case attemptsMade == 6:
		return 5 * time.Minute
	case attemptsMade == 7:
		return 10 * time.Minute
	case attemptsMade == 8:
		return 20 * time.Minute
	case attemptsMade >= 9 && attemptsMade < DefaultMaxAttempts:
		return 30 * time.Minute
	default:
		return 0 // dead_letter
	}
}

// IsTerminal reports whether the row's attempt budget is exhausted.
func IsTerminal(attemptsMade int) bool {
	return attemptsMade >= DefaultMaxAttempts
}
