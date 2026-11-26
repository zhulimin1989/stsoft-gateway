package embed

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// Azure implements protocol.EmbeddingAdapter for Azure OpenAI's deployment-
// scoped embeddings endpoint.
//
// Wire shape:
//   - URL: `{base}/openai/deployments/{deployment}/embeddings?api-version=<ver>`
//   - Auth: `api-key` header
//   - Body: OpenAI-compatible; model field overwritten with plan.UpstreamModel
//     (which is the deployment id for Azure)
//   - APIVersion defaults to "2024-02-01"; route override via plan.APIVersion
type Azure struct{}

func NewAzure() *Azure { return &Azure{} }

var _ protocol.EmbeddingAdapter = (*Azure)(nil)

func (a *Azure) Name() string { return "azure_openai_embed" }

func (a *Azure) BuildEmbeddingRequest(plan model.AttemptPlan, rawBody []byte) (*http.Request, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return nil, err
	}
	modelJSON, _ := json.Marshal(plan.UpstreamModel)
	body["model"] = modelJSON

	outBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	apiVersion := plan.APIVersion
	if apiVersion == "" {
		apiVersion = "2024-02-01"
	}
	method, url := azureRequestTarget(plan, apiVersion)

	req, err := http.NewRequest(method, url, bytes.NewReader(outBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("api-key", plan.APIKey)
	return req, nil
}

func azureRequestTarget(plan model.AttemptPlan, apiVersion string) (string, string) {
	plan.APIVersion = apiVersion
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:        http.MethodPost,
		DefaultPathPrefix:    "/openai/deployments/{upstream_model}",
		DefaultPathTemplate:  "/embeddings",
		DefaultQueryTemplate: "api-version={api_version}",
		StripBaseSuffix:      "/openai",
	})
}
