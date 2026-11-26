# Gateway Vendored Publisher Contracts

This directory vendors the gateway-consumed runtime contract package from
`raytone-lab/tokenplatform-publisher`.

- Source commit: `1fb548701081826fb5a8e793cc18c019eadd83cf` (publisher test; ark video_generation lockstep, ADR-0017)
- Source tag: publisher contracts package 2.8.0
- Package version: `2.8.0`
- Gateway pin: `CONTRACTS_VERSION`

`runtime/` and `golden/` are copied from publisher `contracts/runtime/` and
`contracts/golden/`. `VERSION` is the upstream `contracts/VERSION`; it must
match `CONTRACTS_VERSION`.

## Capability Axis Freeze

Batch 0 of `../ARCH-PASSTHROUGH-REDESIGN.md` freezes the capability/feature/param
axes in `runtime/protocol_bindings_contract.json`. Do not add fields or enum
values for `supported_features`, `supported_params`, `capability_profiles`,
`capability_features`, `capability_params`, `capabilityOverrides`, or
`request_param_policy`.

New protocol conversion support must be added as a whole protocol-to-protocol
bridge/profile. It must not create another feature/param/capability admission
axis. The frozen baseline lives at
`freeze/capability_axes_baseline.json`; changing it requires an architecture
review and an updated `ARCH-REVIEW-APPROVED ... sha256:<snapshot>` marker.

## Sync

From the gateway repository root:

```sh
rm -rf contracts-vendor/runtime contracts-vendor/golden contracts-vendor/VERSION
mkdir -p contracts-vendor
git -C ../tokenplatform-publisher archive <publisher-commit-or-tag> \
  contracts/runtime contracts/golden contracts/VERSION |
  tar -x -C contracts-vendor --strip-components=1
printf '<package-version>\n' > contracts-vendor/CONTRACTS_VERSION
```

Then update `SOURCE`, review the full diff, and run:

```sh
make contracts-gate
make test
make lint
```

The gateway does not consume the npm package directly. This vendored copy plus
the contract gate is the Go-side version pin.
