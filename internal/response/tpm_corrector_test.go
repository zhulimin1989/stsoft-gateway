package response

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

type incrByCall struct {
	key   string
	value int64
}

type mockIncrByRedis struct {
	calls    []incrByCall
	failKeys map[string]error
}

func (m *mockIncrByRedis) IncrBy(_ context.Context, key string, value int64) (int64, error) {
	m.calls = append(m.calls, incrByCall{key: key, value: value})
	if err := m.failKeys[key]; err != nil {
		return 0, err
	}
	return value, nil
}

func tpmReservation(countKey string) model.RateLimitReservation {
	return model.RateLimitReservation{Metric: "tpm", CountKey: countKey}
}

func TestTPMCorrector_NoOpWithoutEstimatedOrActualTokens(t *testing.T) {
	tests := []model.RequestContext{
		{EstimatedTotal: 0, TotalTokens: 10, RateLimitReservations: []model.RateLimitReservation{tpmReservation("gw2:rl:key:k1:tpm:1m:1")}},
		{EstimatedTotal: 10, TotalTokens: 0, RateLimitReservations: []model.RateLimitReservation{tpmReservation("gw2:rl:key:k1:tpm:1m:1")}},
	}

	for _, rc := range tests {
		redis := &mockIncrByRedis{}
		corrector := NewTPMCorrector(redis)

		corrector.Correct(context.Background(), &rc)

		if len(redis.calls) != 0 {
			t.Fatalf("expected no redis calls, got %+v", redis.calls)
		}
	}
}

func TestTPMCorrector_AppliesPositiveDeltaToAllReservations(t *testing.T) {
	redis := &mockIncrByRedis{}
	corrector := NewTPMCorrector(redis)
	rc := &model.RequestContext{
		EstimatedTotal: 100,
		TotalTokens:    130,
		RateLimitReservations: []model.RateLimitReservation{
			tpmReservation("gw2:rl:key:k1:tpm:1m:1"),
			tpmReservation("gw2:rl:tenant:t1:tpm:1m:1"),
			tpmReservation("gw2:rl:provider:openai:tpm:1m:1"),
			tpmReservation("gw2:rl:provider_account:acct-1:tpm:1m:1"),
			tpmReservation("gw2:rl:model:m1:tpm:1m:1"),
			tpmReservation("gw2:rl:upstream_key:u1:tpm:1m:1"),
		},
	}

	corrector.Correct(context.Background(), rc)

	want := []incrByCall{
		{key: "gw2:rl:key:k1:tpm:1m:1", value: 30},
		{key: "gw2:rl:tenant:t1:tpm:1m:1", value: 30},
		{key: "gw2:rl:provider:openai:tpm:1m:1", value: 30},
		{key: "gw2:rl:provider_account:acct-1:tpm:1m:1", value: 30},
		{key: "gw2:rl:model:m1:tpm:1m:1", value: 30},
		{key: "gw2:rl:upstream_key:u1:tpm:1m:1", value: 30},
	}
	if !reflect.DeepEqual(redis.calls, want) {
		t.Fatalf("unexpected redis calls: want %+v got %+v", want, redis.calls)
	}
}

func TestTPMCorrector_ReleasesOverReservationAndSkipsNonTPM(t *testing.T) {
	redis := &mockIncrByRedis{}
	corrector := NewTPMCorrector(redis)
	rc := &model.RequestContext{
		EstimatedTotal: 120,
		TotalTokens:    80,
		RateLimitReservations: []model.RateLimitReservation{
			tpmReservation("gw2:rl:key:k1:tpm:1m:1"),
			{Metric: "rpm", CountKey: "gw2:rl:key:k1:rpm:1m:1"}, // non-tpm: skipped
			tpmReservation("gw2:rl:model:m1:tpm:1m:1"),
		},
	}

	corrector.Correct(context.Background(), rc)

	want := []incrByCall{
		{key: "gw2:rl:key:k1:tpm:1m:1", value: -40},
		{key: "gw2:rl:model:m1:tpm:1m:1", value: -40},
	}
	if !reflect.DeepEqual(redis.calls, want) {
		t.Fatalf("unexpected redis calls: want %+v got %+v", want, redis.calls)
	}
}

func TestTPMCorrector_ContinuesAfterRedisError(t *testing.T) {
	redis := &mockIncrByRedis{
		failKeys: map[string]error{
			"gw2:rl:key:k1:tpm:1m:1": errors.New("boom"),
		},
	}
	corrector := NewTPMCorrector(redis)
	rc := &model.RequestContext{
		EstimatedTotal: 50,
		TotalTokens:    60,
		RateLimitReservations: []model.RateLimitReservation{
			tpmReservation("gw2:rl:key:k1:tpm:1m:1"),
			tpmReservation("gw2:rl:tenant:t1:tpm:1m:1"),
			tpmReservation("gw2:rl:provider:openai:tpm:1m:1"),
			tpmReservation("gw2:rl:model:m1:tpm:1m:1"),
		},
	}

	corrector.Correct(context.Background(), rc)

	want := []incrByCall{
		{key: "gw2:rl:key:k1:tpm:1m:1", value: 10},
		{key: "gw2:rl:tenant:t1:tpm:1m:1", value: 10},
		{key: "gw2:rl:provider:openai:tpm:1m:1", value: 10},
		{key: "gw2:rl:model:m1:tpm:1m:1", value: 10},
	}
	if !reflect.DeepEqual(redis.calls, want) {
		t.Fatalf("unexpected redis calls after error: want %+v got %+v", want, redis.calls)
	}
}

func TestTPMCorrector_CorrectValues_IncludesProviderScopedKeys(t *testing.T) {
	redis := &mockIncrByRedis{}
	corrector := NewTPMCorrector(redis)

	corrector.CorrectValues(
		context.Background(),
		100,
		125,
		[]model.RateLimitReservation{
			tpmReservation("gw2:rl:key:k1:tpm:1m:1"),
			tpmReservation("gw2:rl:tenant:t1:tpm:1m:1"),
			tpmReservation("gw2:rl:provider:openai:tpm:1m:1"),
			tpmReservation("gw2:rl:provider_account:acct-1:tpm:1m:1"),
			tpmReservation("gw2:rl:model:m1:tpm:1m:1"),
			tpmReservation("gw2:rl:upstream_key:u1:tpm:1m:1"),
		},
		"",
		"",
	)

	want := []incrByCall{
		{key: "gw2:rl:key:k1:tpm:1m:1", value: 25},
		{key: "gw2:rl:tenant:t1:tpm:1m:1", value: 25},
		{key: "gw2:rl:provider:openai:tpm:1m:1", value: 25},
		{key: "gw2:rl:provider_account:acct-1:tpm:1m:1", value: 25},
		{key: "gw2:rl:model:m1:tpm:1m:1", value: 25},
		{key: "gw2:rl:upstream_key:u1:tpm:1m:1", value: 25},
	}
	if !reflect.DeepEqual(redis.calls, want) {
		t.Fatalf("unexpected redis calls: want %+v got %+v", want, redis.calls)
	}
}
