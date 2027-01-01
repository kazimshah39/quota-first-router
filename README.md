# Quota First Router

A Codex and Claude OAuth scheduler for **CLIProxyAPI**. **Smart Routing** aims to serve more of your real requests before allowances reset or get used elsewhere. It compares all eligible accounts without changing their CPA priorities, request lengths or credentials. It never calls an AI service to make a pick.

**Smart Routing:** On Windows, routing and in-memory history work, but private disk state, manual priority, warmup and local management integration are unavailable. Use the [matched CPA host](host/README.md) and [private local connection](docs/operations.md#smart-routing) for activity tracking. Without that evidence, the router uses reset times and reservations, not guessed outside activity.

## Example

A has 60% left and resets in two hours. B has 20% left and resets in four hours. With no activity history, A wins. If B repeatedly loses four percentage points every five minutes when CPA has no local work for it, B may run out in 25 minutes. The router can prefer B while that evidence lasts. A forecast does not prove who used the quota.

With similar expected work, B can also win if A resets in 61 minutes and B could run out in 75. If A resets in five minutes instead, that is not a close call: the earlier deadline takes priority. Open **Routing activity** to compare the pick with its strongest eligible alternative using the numbers at decision time. A switch cause compares the pick with the previous account, so it can differ from that comparison.

## Rules

- Requests that only **Codex** or only **Claude** can serve are handled. Mixed-provider requests use CPA's router unchanged.
- **Claude** picks the usable account whose weekly quota resets first and skips used-up accounts. If every account is used up, CPA still decides. Readings come from Claude's replies and a check every 5 minutes. Claude has no estimates, reset credits or warmup, and CPA priority numbers do not order its accounts while the plugin is enabled. See [Claude routing](docs/operations.md#claude-routing). The other rules below describe Codex.
- CPA filters model eligibility, authentication, cooldowns, disabled accounts, attempted accounts, and explicit account pinning before offering candidates.
- Fresh exhausted five-hour, weekly/monthly, or applicable model-specific windows exclude an account. When every offered account is known to be excluded, an automatic Codex selection can stop immediately instead of repeating the same empty round.
- **Manual priority** prefers the chosen member when offered normally. Use **Resume automatic** to clear it. Existing requests are never moved.
- Background planning compares possible first choices under different demand and consumption scenarios. Active requests keep their full reservation. Completed requests awaiting quota confirmation use measured same-window costs when recent evidence supports them, with a conservative fallback otherwise. A prediction never bypasses a cooldown, blocks a usable account by itself, or authorizes recovery.
- Without a reliable prediction the router compares active five-hour and confirmed weekly deadlines. A sliding idle horizon is not an expiry. When the choices are otherwise equal, Codex can keep a healthy pick from the last 10 minutes for this model. Each healthy automatic pick restarts that timer. If CPA supplies a session ID and caller scope, the router remembers the choice for that caller and session. Otherwise it remembers the choice by model. Staying may help reuse cached input, but does not guarantee a cache hit. The account must be within a quarter of the time to the earliest comparable deadline, capped at 15 minutes. This preference turns off when the first deadline is in 5 minutes or less. Stronger expected gains, faster quota loss, pending work or recent errors can win instead. For example, if A was just picked and resets in 60 minutes, keep A if B resets in 55 minutes, but switch to B if it resets in 10 minutes. After a reported 502/503/504, prefer another eligible account with room on that model for up to a minute. If only uncertain options remain, CPA decides subject to exclusions.
- After a reset timestamp passes, request a new observation; do not infer replenishment from a clock alone. Until refreshed, that snapshot is unknown (fail open to CPA).
- [Early refill recovery](docs/operations.md#automatic-quota-recovery) uses two fresh readings and the next normally ranked request. A completed response can lift the matching CPA quota hold. No test prompt or automatic credit redemption is involved.
- Quota polling only reads provider usage. Optional [five-hour warmup](docs/operations.md#optional-codex-warmup) is off by default. It remembers confirmed resets across restarts and can send a small account-pinned request when two fresh checks still show an eligible idle timer.

## Build and checks

Linux amd64 with glibc 2.34+ is the currently runtime-verified platform. Install Go **1.26.10**, a C compiler, make, and Python **3.12+**. The pinned CPA SDK can trigger Go's normal toolchain download. Version **0.1.2** builds all six required platforms, and Darwin/Linux/Windows × amd64/arm64 passed matching native CPA 8.1.0 load/store/routing tests. Tested hosts and runtime limits are documented; oldest-OS runtime coverage is not implied. See [platform support and candidate verification](docs/platform-support.md) for pinned toolchains, macOS TLS isolation, commands and exact limits.

```sh
make GO=go test
make GO=go package cpa
make GO=go integration-test
make GO=go soak-test SOAK_SECONDS=120
```

Output: `dist/quota-first-router.so`. The integration test uses Docker and a pinned Go/Debian image, local TLS fixtures, synthetic credentials, and `--network none`. It mounts the supplied CPA binary read-only and does not touch the running CPA instance. Pull the image before offline execution:

```sh
docker pull golang:1.26-bookworm@sha256:a688600ca24f8a4d3ca77f95b0dd40704a9fc787c826660eb7ba0b641b8b175d
```

Set `GO=go` to use your installed Go. `make cpa` downloads CPA 8.1.0 and verifies both the published checksum and a pinned archive hash; `CPA_BINARY` can override its path. Builds resolve pinned public Go modules, not `references/`.

## Install and observe

**CPA 8.1.0: Linux, macOS and Windows, each amd64/arm64.** The [latest release](https://github.com/kazimshah39/quota-first-router/releases/latest) provides all six native-tested packages. Linux requires glibc 2.34+; macOS binary deployment minimum is 13.0; Windows was tested on Server 2025 amd64 and Windows 11 ARM64. See [platform support](docs/platform-support.md) for precise tested/runtime limits. Older v0.1.0/v0.1.1 releases remain Linux-amd64 only.

The plugin is listed in the official CPA registry. Refresh the plugin store and search for **Quota First Router**. If you use a separate registry, the author’s source is also available; keep any existing sources when adding it:

```yaml
plugins:
  store-sources:
    - https://raw.githubusercontent.com/kazimshah39/quota-first-router/main/registry.json
```

Then refresh the plugin store, search **Quota First Router**, and install it. See [release status](docs/release-status.md) for the official store installation check.

Alternatively download the ZIP matching your OS/architecture and checksums from [GitHub Releases](https://github.com/kazimshah39/quota-first-router/releases), verify SHA-256, and extract the library into CPA's plugin directory. The installer validates checksums automatically; manual extraction requires your own checksum check.

See [operations](docs/operations.md) before enabling the plugin. Start with:

```yaml
plugins:
  enabled: true
  dir: /path/to/plugins
  configs:
    quota-first-router:
      enabled: true
      priority: 100
      poll_interval: 1m
      max_age: 5m
      request_timeout: 10s
```

For a first installation, copy a regular platform library (`.so`, `.dylib`, `.dll`) into the plugin directory. Never overwrite a potentially mapped library during an upgrade; see [version upgrades](docs/operations.md#native-version-upgrades). CPA 8.1.0 supports loading/configuring it through its existing plugin management flow; verify registration, never assume copying alone succeeded. `priority` above orders scheduler **plugins**, not account tiers. CPA 8.1.0 invokes only its highest-priority active scheduler; another scheduler can supersede this one.

- **Enabled** (0.2.0): chooses accounts and skips known exhausted and provider-confirmed Free accounts on Codex-only requests. The preview also chooses Claude accounts on Claude-only requests.
- **Disabled**: CPA routes normally, and the plugin stops polling quota.

Choose the Codex strategy in CPA plugin configuration. Smart Routing is the default; Earliest Reset uses confirmed active reset times instead of forecasts. Claude routing is unchanged. Remove obsolete routing mode and weekly priority keys from older configurations.

### Configuration

| Key | Default | Allowed / meaning |
|---|---|---|
| `routing_strategy` | `smart` | `smart` or `earliest_reset` (Codex only) |
| `poll_interval` | `1m` | `1m`–`1h` |
| `max_age` | `5m` | At least poll interval, at most `1h` |
| `request_timeout` | `10s` | `1s`–`30s`, quota GET timeout |
| `proxy_url` | unset | Mirror CPA's `requests.proxy-url` when set; per-account proxy overrides it. `direct` explicitly disables environment proxies. |

The worker wakes for the next due quota check or after 30 seconds to check the roster, whichever comes first. It polls sequentially with bounded timeouts and backoff. Normal requests only read cached snapshots. 401/403 invalidates a snapshot; transient polling errors preserve the last success until `max_age`.

**Proxy limitation:** CPA's lifecycle configuration does not expose its global upstream proxy to this native plugin. Configure `proxy_url` explicitly when CPA uses `requests.proxy-url`. Per-account `proxy_url` is respected; otherwise Go's environment proxy policy applies. Custom account `base_url` is explicitly unsupported for quota polling and reported, never silently bypassed. Redirects are refused.

## Account quota monitor

The **Quota First Router** page shows quota left, reset timers, Codex reset credits, account filters, picks and polling issues. Selected rows give a short reason; open **Routing activity** for pick comparisons and, in Smart Routing, estimates. An authenticated operator can confirm spending one available reset credit for an account. Open **Routing activity → Routing history** for recent switches, per-account evidence, reported failovers, sampled demand before resets and separate Combo delivery observations. Early refill events show when the router observed a confirmed change, not when the provider refilled; they are separate from scheduled resets and unused quota metrics. For example, two fresh readings of 94% used → 0% used can confirm an early refill; a deadline change alone cannot. Detection only adds a history event; it does not change routing. These reports do not prove client receipt, new usage or exact unused quota. Open **How it works** for short examples. Public HTML is generic; account diagnostics require management login. A pick is not proof of which account served a request. See the [monitor guide](docs/monitor.md) and [release notes](https://github.com/kazimshah39/quota-first-router/releases). Optional warmup is off by default and requires [extra setup on Linux or macOS](docs/operations.md#optional-codex-warmup).

## Authenticated diagnostics

```text
GET   /v0/management/plugins/quota-first-router/status
PATCH /v0/management/plugins/quota-first-router/config
PATCH /v0/management/plugins/quota-first-router/enabled
```

Use existing CPA management authentication. The status response contains mode, snapshot age/reset information, worker health, last decision, each offered account's tier and skip reason, and counters. IDs can include email addresses, but OAuth tokens and raw provider error bodies are never returned. CPA 8.1.0's existing plugin endpoints use the `/v0/management` compatibility path; no CPA core changes are needed.

## Project and references

- [Reference repositories and attribution](docs/references.md)
- [Operation and rollback](docs/operations.md)
- [Verification evidence](docs/verification.md)
- [Comprehensive test matrix](docs/test-matrix.md)
- [Current release and deployment results](docs/release-status.md)
- [Six-platform candidate and native acceptance](docs/platform-support.md)

`references/` contains four independent, ignored Git clones for research (reset-router, CPA, 9router, and official OpenAI Codex). They are not submodules or build dependencies. MIT-licensed code was adapted from WebDevCaptain/quota-reset-router; required attribution is retained. Plugin metadata points to [this project](https://github.com/kazimshah39/quota-first-router); upstream code attribution remains in LICENSE and THIRD_PARTY_NOTICES.md.

Quota endpoints are provider implementation details and can change. Near-empty accounts can be exhausted between polling and inference; CPA handles the resulting failure and retries another eligible account. Cross-account switching may reduce prompt-cache reuse. Explicit pinning/host-retained connections remain under CPA control rather than being forcibly rerouted.
