# Publisher / Gateway Tenant Contract Change

Date: 2026-05-24

## Background

User management is now tenant-scoped for multi-product operations:

```text
userId   = login identity / actor / creator / audit subject
tenantId = account / workspace / billing owner / product account owner
productAccount = tenantId + productId
```

The product has not launched, so there is no historical user-wallet compatibility layer. Publisher and Gateway should treat `tenant_id` as the real account id, not as a user id alias.

## Publisher Changes

Required contract:

- `scope_attrs.tenant_id` must be `ApiKey.tenantId`.
- `scope_attrs.user_id` remains `ApiKey.userId` and is audit-only.
- `scope_attrs.usr.product_id` remains `ApiKey.productId`.
- `scope_attrs.usr.product_slug` remains `Product.slug`.
- API Key metadata sync rejects keys without `tenantId`; it no longer falls back to `userId`.
- Key balance sync reads `tenant_wallet.tenant_id`. If a key is missing `tenantId`, billing deletes/skips that key-balance instead of publishing a user wallet balance.

Publisher implementation impact:

- If Publisher stores `tenant_id` as an opaque scope attribute, no schema change is required.
- If Publisher policies, rate limits, partitions, or dashboards assume `tenant_id == userId`, update them to treat `tenant_id` as account/workspace id.
- Rebuild any policy cache keyed by old user-based `tenant_id` after billing replays API keys.

After deployment, run Publisher replay from Admin for:

- API Key metadata
- Key balance

## Gateway Changes

API-key traffic:

- Gateway must use Publisher `key_id` as billing `apiKeyId`.
- Gateway must not send raw key or key hash as `apiKeyId`.
- Gateway should propagate the account id from Publisher key metadata as `tenant_id` in RequestEvent (`base.tenant_id` or `base.labels.tenant_id`) when available.
- Billing treats local `ApiKey.tenantId` as authoritative. If the Gateway event has a different `tenant_id`, billing still charges the bound tenant but records a mismatch reason for audit/metrics.
- If the local API Key has no `tenantId`, billing rejects usage; Gateway should not rely on event `tenant_id` to repair an unbound key.

Non-API-key fallback traffic:

- `tenantId` is required for `/usage/quote`, `/usage/authorize`, `/usage/deduct`, and RequestEvent billing when no `apiKeyId` exists.
- Billing validates that `tenantId` belongs to the resolved user; invalid membership is rejected.

## RequestEvent Field Mapping

| Event field | Required meaning |
| --- | --- |
| `base.key_id` | Billing `ApiKey.id`; maps to `apiKeyId` |
| `base.tenant_id` / `base.labels.tenant_id` | Real `Tenant.id`; account/workspace id |
| `base.labels.user_id` | Actor or creator user id, audit only |
| `base.labels.product_id` / `usr.product_id` | Product id |
| `base.labels.product_slug` / `usr.product_slug` | Product slug |

## Rollout Checklist

- Billing DB migrations are applied before traffic.
- Publisher API key metadata replay succeeds.
- Publisher key-balance replay succeeds.
- Gateway emits RequestEvent with `key_id` and tenant-scoped `tenant_id`.
- Gateway stops treating `tenant_id` as a user id in logs, policy scopes, dashboards, and partition keys.
- Monitor `gateway_tenant_api_key_mismatch` and `gateway_tenant_api_key_unbound_tenant_ignored` after rollout; both should stay at zero.
