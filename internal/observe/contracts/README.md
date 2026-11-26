# Gateway Event Contracts

## Owner

The gateway team owns the event wire contracts in this directory. Downstream
consumers, including billing, reporting, audit, and data pipelines, sync these
schemas from the gateway repository.

## Source Of Truth

- Go structs and constants:
  - `internal/model/events.go`
  - `internal/model/request_events.go`
  - `internal/model/raw_body_event.go`
- JSON Schema lock files:
  - `internal/observe/contracts/*.schema.json`
- Lockstep test:
  - `internal/observe/schema_contract_test.go`

Each schema carries top-level `event_type`, `version`, and
`min_supported_version` metadata. These values must match the Go constants for
the corresponding event.

## Event Ownership

- `UsageEvent v2` on `gateway.usage_events` is the billing and metering
  authority. Billing calculates cost on the consumer side from UsageEvent v2 and
  tariff data.
- `RequestEvent` is audit/debug-only. It records request lifecycle, routing,
  attempts, errors, traces, and field dispositions for investigation.
- `RawBodyEvent` is the raw-body/audit stream.
- `OpsEvent` is for gateway platform operations.

## Change Process

1. Change the Go struct or event constants first.
2. Run the contract test and confirm it fails:

   ```sh
   go test ./internal/observe -run TestEventSchemaContracts -count=1
   ```

3. Refresh schemas only after confirming the drift is intentional:

   ```sh
   GATEWAY_UPDATE_SCHEMAS=1 go test ./internal/observe -run TestEventSchemaContracts -count=1
   ```

4. Review the generated schema diff, including required fields and metadata.
5. Update event docs when semantics or consumer responsibilities change.
6. Notify downstream consumers and coordinate lockstep rollout before merging a
   breaking change.

## Version Rules

- Additive optional fields keep the current event version.
- Removing a field, renaming a JSON key, changing a JSON type, or changing field
  semantics requires a version bump.
- Raising `min_supported_version` means older decoders cannot safely parse the
  event and must reject or dead-letter it.
- Do not add gateway-computed cost fields to event schemas. Cost belongs to the
  billing consumer.
