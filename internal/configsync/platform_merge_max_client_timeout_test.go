package configsync

import "testing"

func TestMaxClientTimeout_MissingFieldFallsBackToBuiltin240s(t *testing.T) {
	resolved, _ := ResolvePlatformWithDefaults(
		&PlatformConfig{},
		[]byte(`{}`),
		yamlDefaults(),
	)
	if resolved == nil {
		t.Fatal("resolved must not be nil")
	}
	if resolved.MaxClientTimeout != HardcodedMaxClientTimeoutMs {
		t.Fatalf("MaxClientTimeout: got %d, want builtin %d", resolved.MaxClientTimeout, HardcodedMaxClientTimeoutMs)
	}
	if resolved.MaxClientTimeout == 600000 {
		t.Fatal("MaxClientTimeout 不得回落到 ingress 的隐式 600000")
	}
	if resolved.MaxClientTimeout != 240000 {
		t.Fatalf("内置默认应为 240000（低于 ingress 300s），got %d", resolved.MaxClientTimeout)
	}
}

func TestMaxClientTimeout_RedisExplicitValueWins(t *testing.T) {
	redis := PlatformConfig{MaxClientTimeout: 180000}
	resolved, _ := ResolvePlatformWithDefaults(
		&redis,
		[]byte(`{"max_client_timeout_ms": 180000}`),
		yamlDefaults(),
	)
	if resolved.MaxClientTimeout != 180000 {
		t.Fatalf("MaxClientTimeout: got %d, want Redis explicit 180000", resolved.MaxClientTimeout)
	}
}

func TestMaxClientTimeout_RemoteAboveCapIsClamped(t *testing.T) {
	redis := PlatformConfig{MaxClientTimeout: 600000}
	resolved, res := ResolvePlatformWithDefaults(
		&redis,
		[]byte(`{"max_client_timeout_ms": 600000}`),
		yamlDefaults(),
	)
	if resolved.MaxClientTimeout != HardcodedMaxClientTimeoutMs {
		t.Fatalf("远程调大必须被夹回 %d，实际 %d", HardcodedMaxClientTimeoutMs, resolved.MaxClientTimeout)
	}
	found := false
	for _, r := range res {
		if r.Field == "MaxClientTimeout" && r.Reason == "clamped_to_safety_cap" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected clamped_to_safety_cap resolution for MaxClientTimeout")
	}
}

func TestMaxClientTimeout_BuiltinDefaultsAreChainConsistent(t *testing.T) {
	if HardcodedDefaultTimeoutMs > HardcodedMaxClientTimeoutMs {
		t.Fatalf("default(%d) 不得大于 max_client_timeout(%d)", HardcodedDefaultTimeoutMs, HardcodedMaxClientTimeoutMs)
	}
	if HardcodedMaxClientTimeoutMs >= 300000 {
		t.Fatalf("max_client_timeout(%d) 必须严格小于 ingress 的 300000，否则 nginx 会先断",
			HardcodedMaxClientTimeoutMs)
	}
	if HardcodedStreamTimeoutMs != 1800000 {
		t.Fatalf("stream timeout 应保持 1800s，got %d", HardcodedStreamTimeoutMs)
	}
}
