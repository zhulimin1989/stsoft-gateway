package providerctl

import "errors"

var ErrOverBudget = errors.New("provider over budget")

// Test-Audit-Findings #21: RedisGetter was a tiny read-only Redis facade
// for the standalone provider/account CC gates, all of which were dead
// code. With those gates removed it has no callers.
