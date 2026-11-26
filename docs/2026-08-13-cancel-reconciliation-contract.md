# Cancelled upstream usage reconciliation contract

## Scope

This contract covers an upstream request whose full HTTP request was written,
but whose authoritative terminal usage was not observed because of timeout,
cancellation, truncation, or a similar transport failure.

Gateway must not synthesize a provider request id or promote a local token
estimate to provider truth. It emits the best local estimate (when available)
and a provider-reconciliation anchor instead.

## Binding configuration

Correlation is explicitly selected per protocol binding:

```json
{
  "request_correlation_mode": "gateway_header_and_user_agent"
}
```

Supported modes are `none`, `gateway_header`, `user_agent`, and
`gateway_header_and_user_agent`. The combined mode sends the generated Gateway
request id as both `X-Gateway-Request-ID` and the searchable User-Agent marker
`tokenplatform-gateway request_id/<request_id>`. Provider-specific behavior is
configuration data; transport contains no provider-id or base-URL branch.

`upstream_request_id` remains reserved for a provider-issued response id. The
Gateway-owned id is emitted separately as `upstream_correlation_id`.

## UsageEvent evidence

An ambiguous terminal request carries:

- `upstream_started=true` only after `net/http` confirms the complete request
  and body were written without error;
- `response_started=true` after the first upstream response byte;
- `upstream_correlation_id` and `upstream_correlation_mode` when correlation
  was configured;
- `provider_account_ref` and `provider_credential_ref` for statement scope;
- `usage_evidence.status=missing|partial|invalid` as observed;
- `provider_reconciliation_required=true`;
- provider truth only when a presence-aware provider usage snapshot exists.

The Gateway also increments `gw_provider_reconciliation_anchor_total` and adds
a critical `provider_reconciliation_anchor` alert to RequestEvent.

Pre-upstream rejection, DNS failure, refused connection, and TLS setup failure
do not satisfy `upstream_started` and therefore do not create a false
reconciliation anchor.

## Downstream settlement rule

`token_source=estimated` (bytes/4) is operational evidence only — not
customer-settleable. Gateway rolls back quota on `disconnect_stage=stream_mid`
when only an estimate is available; Billing keeps customer settlement at
`CUSTOMER_PROTECTIVE_ZERO` and uses the reconciliation anchor to locate the
provider request/statement row. A later correction must be request-scoped and
idempotent; aggregate spreadsheet differences are not valid correction input.

Rollout order is Gateway contract first, Publisher contract/config second,
then provider-binding republish. Statement ingestion and correction receipts
remain Billing-owned; Gateway never calls provider billing APIs from the hot
request path.
