# Release status

## v0.3.0 — published, six native targets and official store verified

- [GitHub release](https://github.com/kazimshah39/quota-first-router/releases/tag/v0.3.0) and [release notes](releases/0.3.0.md). This release adds Smart Routing, Claude scheduling, routing history and optional recovery endpoint detection.
- [Exact-source CI](https://github.com/kazimshah39/quota-first-router/actions/runs/53132986155) passed all six native targets at `79b0cb6`. [Publication](https://github.com/kazimshah39/quota-first-router/actions/runs/53135076808) used that commit. All six public archives and `checksums.txt` matched the verified assets byte for byte.
- Disposable stock CPA 8.1.0 on Linux amd64 discovered, installed, disabled and reinstalled v0.3.0 through both the default store and the author registry. Both installed libraries matched the public package.

## v0.2.3 — published, six native targets and official store verified

- [GitHub release](https://github.com/kazimshah39/quota-first-router/releases/tag/v0.2.3) and [release notes](releases/0.2.3.md). The release adds Earliest reset routing, Manual priority, early refill recovery, simplified warmup and a compact tiered monitor with reset countdowns under the bars.
- [Exact-source CI](https://github.com/kazimshah39/quota-first-router/actions/runs/49837368427) passed for source `b06ed28`, including all six native targets on stock CPA 8.1.0. [Publication](https://github.com/kazimshah39/quota-first-router/actions/runs/49956868210) passed. All six public ZIPs and `checksums.txt` matched the verified CI assets byte for byte.
- Disposable stock CPA 8.1.0 discovered and installed v0.2.3 from the official store, verified the defaults and updated monitor, and passed disable and reinstall. The installed Linux amd64 library matched the public package.
- Separate Linux amd64 tests on the [matched CPA 8.1.13 build](../host/README.md) passed Manual priority, early refill recovery, warmup handoff and reset-credit redemption using synthetic accounts. Publication did not change the live preview or its settings.

## v0.2.2 — published, six native targets and official store verified

- [GitHub release](https://github.com/kazimshah39/quota-first-router/releases/tag/v0.2.2) and [release notes](releases/0.2.2.md). The release adds optional weekly reset priority and updates the monitor help. The feature is off by default.
- [Exact-source CI](https://github.com/kazimshah39/quota-first-router/actions/runs/46332970495) passed for source `17bc0fe`, including all six native targets. [Publication](https://github.com/kazimshah39/quota-first-router/actions/runs/46334331275) passed. All six public ZIPs and `checksums.txt` matched the verified CI assets byte for byte.
- Disposable CPA 8.1.0 installed v0.2.2 from the official store, verified the default tier-first policy and updated help, and passed disable and reinstall. The installed Linux amd64 library matched the public package. Publication did not change the live preview or its settings.

## v0.2.1 — published, six native targets verified, deployed live

- [GitHub release](https://github.com/kazimshah39/quota-first-router/releases/tag/v0.2.1) and [release notes](releases/0.2.1.md). All six public ZIPs and `checksums.txt` matched the verified artifacts from [CI 46112384248](https://github.com/kazimshah39/quota-first-router/actions/runs/46112384248), source `04152c7`. [Publication run 46113256059](https://github.com/kazimshah39/quota-first-router/actions/runs/46113256059) passed.
- Disposable CPA 8.1.0 verified discovery, installation, defaults, disable, and reinstall from the official store. The downloaded Linux amd64 library matched the tested release package.
- The installed live CPA switched from the reviewed preview to that exact public library using a new versioned file. Nine account quota snapshots were fresh. Routing priorities, unrelated settings, and process IDs were unchanged.

## v0.2.0 — published, six native targets verified

- [Immutable GitHub release](https://github.com/kazimshah39/quota-first-router/releases/tag/v0.2.0): Linux, macOS and Windows ZIPs for amd64 and arm64, plus `checksums.txt`. The public downloads matched the tested artifacts byte for byte.
- [Exact-source CI 45948173964](https://github.com/kazimshah39/quota-first-router/actions/runs/45948173964), source `c612438`: six matching native CPA 8.1.0 store/routing/monitor runs, hash-bound artifact verification, clean-export reproducibility and Linux soak passed. Windows arm64 race is unsupported; Windows warmup is disabled.
- [Publication run 45949572179](https://github.com/kazimshah39/quota-first-router/actions/runs/45949572179) passed. A disposable CPA 8.1.0 installed 0.2.0 from the official default registry and verified its monitor, help, defaults, disable and reinstall. The installed Linux library matched the tested artifact (`c08dd9b69e6f08e2127f6acb157f1a061fd03099c73e5299b2305a222017b8b6`).
- The released Linux amd64 library also passed disposable CPA 8.1.0 idle warmup: exact GPT-6 Luna pin, Free and exhausted accounts skipped, one durable attempt, and a confirmed new timer. This is separate from the six-platform routing/monitor checks.
- See [release notes](releases/0.2.0.md) for features, upgrade steps and warmup requirements. The private preview is a separate deployment and was not changed by publication.

## v0.1.2 — published, six native targets verified, deployed active

- [Immutable release](https://github.com/kazimshah39/quota-first-router/releases/tag/v0.1.2): Darwin/Linux/Windows × amd64/arm64 ZIPs plus complete sorted checksums.
- [Exact-tag-source CI 45787741456](https://github.com/kazimshah39/quota-first-router/actions/runs/45787741456), source `ee40117`: all six matching native CPA 8.1.0 store/load/routing/polling/rollback lanes and complete hash-bound artifact gate **passed**. Native unit/vet/supported race and clean-export comparisons passed; windows/arm64 race is unsupported, not claimed passed.
- [Manual publication 45789625479](https://github.com/kazimshah39/quota-first-router/actions/runs/45789625479): **passed**. All six public ZIPs and checksums were downloaded and byte-compared to the native-tested CI artifacts.
- Real public custom-store discovery/install/reinstall passed shadow 1m/5m defaults, active/disable and disposable-host restart. Installed Linux library SHA256: `81e3bd5c4740b8d7cc6a7288e1f217e0632597178beae70910c5c360dc820527`. That exact store-downloaded library passed the original CPA routing/failure/tools/cancellation suite and 120s soak: **1,336 requests**, RSS KiB **74,024–78,268**, final **77,072**.
- Production loaded the exact public library from new `quota-first-router-v0.1.2.so` after protected backup and shadow verification; no shared-service restart or mapped-file overwrite. Live matrix **26/26** across four available models/protocols/streaming/concurrency/tool call. Global last-decision snapshots are not per-request attribution evidence during shared/parallel traffic; a separate **six-request uncontended counter-checked gate** verified independent tier/reset order, actual read-only usage attribution, forced tool call and output follow-up. It passed after natural observation. All nine accounts had **three distinct successful natural quota snapshots over 180.4s**, no worker failure, active **1m polling / 5m max age**. Unrelated config, all nine tier/disabled records, prior libraries and paused-monitor hashes were preserved.
- [Platform issue #1](https://github.com/kazimshah39/quota-first-router/issues/1) is **closed as completed**. Registry-only [store PR #404](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store/pull/404) subsequently merged, adding the plugin to the official default registry. Earlier PR #402 stays closed.

See [platform support](platform-support.md), [release notes](releases/0.1.2.md), [native evidence](evidence/0.1.2/README.md) and [sanitized public/production results](evidence/0.1.2/public-verification.json). The monitor is not included in v0.1.2. Existing v0.1.0/v0.1.1 releases and assets were not modified.

## v0.1.1 — published and deployed

- Release: https://github.com/kazimshah39/quota-first-router/releases/tag/v0.1.1
- Source: `754f859`; follow-up CI archive-name fix: `278333e`.
- Release verification/publish run: https://github.com/kazimshah39/quota-first-router/actions/runs/45562317076 — passed.
- Main CI: https://github.com/kazimshah39/quota-first-router/actions/runs/45562878396 — passed. The first main run exposed a hard-coded v0.1.0 reproducibility filename; this was fixed to use the source version.
- Public ZIP SHA256: `bb38c37da67cf91007ed0e58b487a673fd3f7f8d88a8a1803c61d62b37781e61`.
- Store-downloaded and live-loaded library SHA256: `e5d9444ba01b037ee8ae6472b6655b270f27e58060fad7262989a2e2cf51dece`.

The real CPA store installer discovered the public custom registry, downloaded and checksum-verified v0.1.1, confirmed shadow/1m/5m defaults, exercised active/disable, and reinstalled after restarting only its disposable host. The store-downloaded library then passed the expanded actual-CPA protocol/failure/tool/cancellation integration suite.

Production switched from public v0.1.0 to public v0.1.1 using a new versioned regular file and CPA's desired-version configuration; neither a mapped library overwrite nor a shared-service restart was needed. Protected backups are retained locally. Final v0.1.1 live matrix passed **26/26** bounded requests across four available models, both protocols/streaming modes, parallel requests and a forced tool call. A separate six-request gate independently ranked the offered top-tier reset order, confirmed actual account attribution through read-only usage records, and verified a complete function-call/output follow-up. Nine enabled accounts had fresh error-free snapshots; account tiers/disabled flags and unrelated settings were preserved.

The final-code ten-minute mixed-protocol synthetic soak completed **7,616 requests** with background polling and CPA RSS **75,332–80,632 KiB** (final **79,340 KiB**), under `GOGC=20`/`GOMEMLIMIT=256MiB`. The remaining exhaustion/failover/rollback assertions passed afterward. The synthetic all-exhausted case intentionally logs a 503; it is an expected negative test, not a soak failure. An earlier 7,800-request soak passed its load phase but failed an immediate 429-recovery assertion; the harness now waits for the host cooldown and does not claim recovery from 401 by verification alone.

Browser testing verified discovery, mode saves, disable/reenable and rollback inference, and showed v0.1.1 running after refresh. See [test matrix](test-matrix.md) for coverage, parser regressions and explicit limits. Final uninterrupted v0.1.1 observation covered **630.7 seconds**, recording **nine distinct successful quota snapshots for each of nine accounts**, with no worker failure. All nine had error-free quota snapshots at completion. The six-request independent ordering/usage/tool-follow-up gate passed again after observation. Deployment remains **active**, with **1m polling / 5m max age**. No account tiers/disabled flags or unrelated settings changed. Final documentation CI: https://github.com/kazimshah39/quota-first-router/actions/runs/45563831596 — passed.

## v0.1.0 — published

- Repository: https://github.com/kazimshah39/quota-first-router
- Stable release: https://github.com/kazimshah39/quota-first-router/releases/tag/v0.1.0
- Supported platform: **Linux amd64/glibc 2.34+, CPA 8.1.0, Codex OAuth**.
- Default: **shadow mode**, **1m quota polling**, **5m maximum snapshot age**.
- CI passed: https://github.com/kazimshah39/quota-first-router/actions/runs/45556190680
- Release checks passed: https://github.com/kazimshah39/quota-first-router/actions/runs/45556640103

Assets:

- [Linux amd64 ZIP](https://github.com/kazimshah39/quota-first-router/releases/download/v0.1.0/quota-first-router_0.1.0_linux_amd64.zip)
- [checksums.txt](https://github.com/kazimshah39/quota-first-router/releases/download/v0.1.0/checksums.txt)
- ZIP SHA256: `ca672536ef50ef554724b0e70e07cb4fe7788a31a1176c3264072c797a6be6e8`

## Installer verification

The published release was discovered through the author's public custom registry and installed through an isolated CPA 8.1.0's real plugin-store API. CPA downloaded and checksum-verified the public ZIP. Checks confirmed version 0.1.0, default shadow/1m/5m configuration, active toggle, disable, and same-version reinstall after restarting only the disposable test host.

The library downloaded by that installer passed the full synthetic routing suite again. This is not a claim of a two-version upgrade test: v0.1.0 is the first version. The CI/release checks also passed a two-minute soak under GC pressure, concurrent/streaming tests and clean-source reproducibility.

## Official plugin-store listing

[PR #404](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store/pull/404) merged on 2026-11-26. The [official default registry](https://raw.githubusercontent.com/router-for-me/CLIProxyAPI-Plugins-Store/main/registry.json) contains `quota-first-router` and uses GitHub releases for installation. Historical PR #402 is closed and platform issue #1 is resolved.

Install now by adding this custom registry source, retaining existing sources:

```yaml
plugins:
  store-sources:
    - https://raw.githubusercontent.com/kazimshah39/quota-first-router/main/registry.json
```

Refresh the store, search **Quota First Router**, and follow the README for the version you install. Publication does not activate the plugin on an existing server.
