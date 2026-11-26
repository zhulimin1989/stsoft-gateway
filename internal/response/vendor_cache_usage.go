package response

import (
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerusage"
)

func applyVendorCacheUsageAliases(rc *model.RequestContext, body []byte) {
	providerusage.ApplyVendorCacheUsageAliases(rc, body)
}
