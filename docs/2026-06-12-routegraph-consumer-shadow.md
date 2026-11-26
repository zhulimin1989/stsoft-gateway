# Gateway Route Graph Consumer Shadow

Date: 2026-06-12

## Scope

The gateway now has a shadow consumer for product-level `route_graph` policies stored in Redis hash `gw:product_policies`.

This release is intentionally shadow-only for live traffic:

- `ProductRouteResolver` computes a `ProductRouteDecision` after `catalog.Resolve(logicalModel)`.
- `Mode=none` and `Mode=shadow` never mutate the route list or attempt plan.
- Enforce overlay code exists for future rollout tests, but the planner gate defaults off and production wiring does not enable it.
- The gateway treats product-channel provider IDs as opaque strings. Contract fixtures use `pc_<product_channel_id>`, but the gateway does not parse that format.

## Redis Contract

`gw:product_policies`

- Type: Redis hash.
- Field: `product_id`.
- Value: JSON `ProductRuntimePolicy`.
- Runtime fields consumed by gateway: `schema_version`, `revision`, `product_id`, `status`, `route_graph_required`, `route_graph_enforcement`, and `route_graph`.

The `route_graph` contains:

- `product_channels`: candidates with `id`, `channel_id`, `provider_id`, `allowed_models`, `denied_models`, `priority`, `weight`, `max_rpm`, `max_tpm`, and `status`.
- `groups`: named targets with `strategy` and ordered members.
- `assignments`: `USER` / `USER_SEGMENT` rules with `model_pattern`, `client_compatibility`, `target_type`, `target_id`, `mode` (`ONLY` or `PREFER`), and `priority`.
- `default_target`: fallback target when no assignment matches.

## Loader Behavior

Configsync builds a `ProductRouteIndex` on cold start and product-policy hot reload.

Before installing a snapshot, the loader validates every route-graph `provider_id` against the currently loaded gateway execution identity:

- `RouteConfig.providers[*].provider_id`
- `ProviderInfo.id`
- `KeyPool.meta.provider_id`
- provider-level `EffectivePolicy.scope_id` when provider policies are present

Invalid snapshots preserve last-good and record a `product_route_snapshot_rejected` rejection. Future schema versions are skipped on cold load and fail closed on hot reload, matching the existing schema guard pattern.

## Request Scope

Route-graph matching uses explicit fields materialized after key validation:

- `product_id`
- `user_id`
- `segment_ids`
- `client_compat`

These values come only from `KeyMeta.ScopeAttrs`. Request body `user` and User-Agent are not trusted for routing. `segment_ids` is comma-separated, capped, and restricted to `[a-zA-Z0-9._:-]`.

## Planner Semantics

Resolver order:

1. Resolve the logical model routes from the model catalog.
2. Apply any explicit provider hint.
3. Compute product route decision and emit decision audit.
4. In shadow/default production mode, continue with the original routes unchanged.
5. In future gated enforce mode, apply `ONLY` or `PREFER` overlay before the existing route policy and selector chain.

Session affinity wins over route graph. A hit on `previous_response_id` bypasses route-graph overlay and emits `route_graph_bypassed_by_session_affinity`.

## Audit

The request decision audit step uses component `product_route_resolver` and records:

- product and assignment fields: `product_id`, `assignment_id`, `assignment_mode`
- target fields: `target_type`, `target_id`
- candidates: `primary_candidates`, `default_candidates`
- revisions: `policy_revision`, `route_graph_revision`, `snapshot_epoch`
- model fields: `requested_model`, `resolved_model`
- diagnostics: `decision_reason`, `error_code`, `error_message`, `current_providers`, `chosen_vs_current_diff`

`chosen_vs_current_diff` shows whether the route graph would have changed the first provider compared with current routing, without changing the attempt plan in this release.

