package embed

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestZhipu_URL(t *testing.T) {
	a := NewZhipu()
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "embedding-3",
		APIKey:        "id.secret",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://open.bigmodel.cn/api/paas/v4/embeddings"; req.URL.String() != want {
		t.Errorf("url = %q, want %q", req.URL.String(), want)
	}
}

// P1-4 fix mirrored to embed: id.secret keys produce a JWT (3-segment),
// other key formats pass through as Bearer. Legacy embed adapter only
// accepted id.secret — bare Bearer keys would error before.
func TestZhipu_JWTForDottedKey(t *testing.T) {
	a := NewZhipu()
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "embedding-3",
		APIKey:        "myid.mysecret",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("auth = %q", auth)
	}
	token := strings.TrimPrefix(auth, "Bearer ")
	if got := len(strings.Split(token, ".")); got != 3 {
		t.Errorf("JWT parts = %d, want 3", got)
	}
}

func TestZhipu_BearerForNonDottedKey(t *testing.T) {
	a := NewZhipu()
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "embedding-3",
		APIKey:        "plain-key-no-dot",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatalf("non-dotted key should succeed: %v", err)
	}
	if got, want := req.Header.Get("Authorization"), "Bearer plain-key-no-dot"; got != want {
		t.Errorf("auth = %q, want %q", got, want)
	}
}

func TestZhipu_UsesOutboundSpec(t *testing.T) {
	a := NewZhipu()
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "embedding-3",
		APIKey:        "plain-key-no-dot",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/api/paas/v4",
			PathTemplate: "/embeddings",
			AuthScheme:   "jwt-or-bearer",
		},
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://open.bigmodel.cn/api/paas/v4/embeddings"; req.URL.String() != want {
		t.Fatalf("url=%q, want %q", req.URL.String(), want)
	}
	if got, want := req.Header.Get("Authorization"), "Bearer plain-key-no-dot"; got != want {
		t.Fatalf("auth=%q, want %q", got, want)
	}
}

func TestZhipu_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewZhipu()
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "embedding-3",
		APIKey:        "plain-key-no-dot",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://open.bigmodel.cn/api/paas/v4/embeddings"; req.URL.String() != want {
		t.Fatalf("url=%q, want legacy URL %q", req.URL.String(), want)
	}
}

func TestZhipu_Name(t *testing.T) {
	if got, want := NewZhipu().Name(), "zhipu_v4_embed"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}
