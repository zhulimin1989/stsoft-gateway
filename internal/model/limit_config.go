package model

import (
	"fmt"
	"strings"
)

// LimitConfig is the gateway-side static or semi-static limit contract loaded
// from Redis. It intentionally excludes runtime pending/settled state.
type LimitConfig struct {
	ScopeType         string `json:"scope_type"`
	ScopeID           string `json:"scope_id"`
	Metric            string `json:"metric"`
	HardLimitMicroUSD int64  `json:"hard_limit_micro_usd"`
	PeriodKind        string `json:"period_kind,omitempty"`
	LowWaterMicroUSD  int64  `json:"low_water_micro_usd,omitempty"`
	ContractEndAt     string `json:"contract_end_at,omitempty"`
	ConfigRevision    int64  `json:"config_revision,omitempty"`
	StateEpoch        int64  `json:"state_epoch,omitempty"`
	UpdatedAtUnix     int64  `json:"updated_at_unix,omitempty"`
}

func (c *LimitConfig) Validate() error {
	if c == nil {
		return fmt.Errorf("limit config is nil")
	}
	if strings.TrimSpace(c.ScopeType) == "" {
		return fmt.Errorf("limit config scope_type is required")
	}
	if strings.TrimSpace(c.ScopeID) == "" {
		return fmt.Errorf("limit config scope_id is required")
	}
	if strings.TrimSpace(c.Metric) == "" {
		return fmt.Errorf("limit config metric is required")
	}
	if c.HardLimitMicroUSD < 0 {
		return fmt.Errorf("limit config hard_limit_micro_usd must be non-negative")
	}
	return nil
}
