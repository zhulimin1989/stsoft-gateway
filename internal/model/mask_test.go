package model

import "testing"

// --------------------------------------------------------------------------
// PR-22AA: MaskAPIKey + upstream URL on failed attempt event.
//
// On a failed upstream attempt the operator wants to answer two
// questions immediately: "is the URL right? is the key right?". URLs
// aren't sensitive (per ops directive — base URL is platform-public)
// so they go in raw. API keys ARE sensitive — we emit a fingerprint
// (first/last chars) that the operator can match against KMS records.
// --------------------------------------------------------------------------

func TestMaskAPIKey_Empty(t *testing.T) {
	if got := MaskAPIKey(""); got != "" {
		t.Errorf("empty input must return empty; got %q", got)
	}
}

// Bug it prevents: operator can't even tell whether the key is roughly
// correct because the mask hides every character. Per ops feedback "至
// 少保留前后一个字母,方便排查问题" we always show first + last char,
// even for short keys.
func TestMaskAPIKey_SingleChar(t *testing.T) {
	// Length 1: front == back, just emit it.
	if got := MaskAPIKey("a"); got != "a" {
		t.Errorf("single char must pass through; got %q", got)
	}
}

func TestMaskAPIKey_ShortKey_KeepsFirstAndLast(t *testing.T) {
	cases := map[string]string{
		"ab":       "a...b",
		"abc":      "a...c",
		"abcdefgh": "a...h", // 8 chars
	}
	for in, want := range cases {
		if got := MaskAPIKey(in); got != want {
			t.Errorf("MaskAPIKey(%q): want %q, got %q", in, want, got)
		}
	}
}

// Bug it prevents: operator can't match the value against their KMS
// records because the mask redacts everything in the middle. For long
// keys we keep 4 + 4 (the typical "tk-abc1...wxyz" fingerprint).
func TestMaskAPIKey_LongKey_KeepsFourPrefixAndSuffix(t *testing.T) {
	got := MaskAPIKey("sk-abcdef1234567890wxyz")
	want := "sk-a...wxyz"
	if got != want {
		t.Errorf("MaskAPIKey: want %q, got %q", want, got)
	}
}

// --------------------------------------------------------------------------
// AddAttempt populates the new diagnostic fields ONLY on failure (user
// spec: "在provider调用失败的event中增加"). Success path stays as before.
// --------------------------------------------------------------------------

func TestAddAttempt_Failure_PopulatesMaskedURLAndKey(t *testing.T) {
	rc := &RequestContext{}
	plan := AttemptPlan{
		ProviderID: "p1", KeyID: "k1",
		BaseURL: "https://api.openai.com/v1",
		APIKey:  "sk-abcdef1234567890wxyz",
	}
	res := &UpstreamResult{Success: false, StatusCode: 500}
	rc.AddAttempt(plan, 1, res, "fallback")

	if len(rc.EventAttempts) != 1 {
		t.Fatalf("want 1 attempt, got %d", len(rc.EventAttempts))
	}
	a := rc.EventAttempts[0]
	if a.UpstreamURL != "https://api.openai.com/v1" {
		t.Errorf("UpstreamURL: want masked base, got %q", a.UpstreamURL)
	}
	if a.UpstreamAPIKeyMasked != "sk-a...wxyz" {
		t.Errorf("UpstreamAPIKeyMasked: want sk-a...wxyz, got %q", a.UpstreamAPIKeyMasked)
	}
}

func TestAddAttempt_Success_DoesNotPopulateMaskedURLAndKey(t *testing.T) {
	rc := &RequestContext{}
	plan := AttemptPlan{
		ProviderID: "p1", KeyID: "k1",
		BaseURL: "https://api.openai.com/v1",
		APIKey:  "sk-abcdef1234567890wxyz",
	}
	res := &UpstreamResult{Success: true, StatusCode: 200}
	rc.AddAttempt(plan, 1, res, "success")

	if len(rc.EventAttempts) != 1 {
		t.Fatalf("want 1 attempt, got %d", len(rc.EventAttempts))
	}
	a := rc.EventAttempts[0]
	if a.UpstreamURL != "" || a.UpstreamAPIKeyMasked != "" {
		t.Errorf("success attempt must not carry diag fields; got url=%q key=%q",
			a.UpstreamURL, a.UpstreamAPIKeyMasked)
	}
}

func TestAddAttempt_Failure_EmptyPlanLeavesFieldsEmpty(t *testing.T) {
	rc := &RequestContext{}
	plan := AttemptPlan{ProviderID: "p1", KeyID: "k1"} // no BaseURL, no APIKey
	res := &UpstreamResult{Success: false, StatusCode: 500}
	rc.AddAttempt(plan, 1, res, "fallback")

	a := rc.EventAttempts[0]
	if a.UpstreamURL != "" || a.UpstreamAPIKeyMasked != "" {
		t.Errorf("empty plan must leave diag fields empty; got url=%q key=%q",
			a.UpstreamURL, a.UpstreamAPIKeyMasked)
	}
}
