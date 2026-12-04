# Operation and rollback

## Monitor and routing in 0.2.0

See [monitor guide](monitor.md) for menu/direct paths, memory-only fallback login, public-shell/private-API split, health/reason meanings, history reset/eviction and disabled-route recovery. Reloading the monitor does not refresh provider quota or change config. The separate **Reset limits** action requires management access and confirmation, uses one available Codex reset credit, and triggers a quota check for that account. The monitor does not prove actual request outcomes. Version 0.2.0 has no separate routing mode. Use CPA’s **Enabled** switch. Turning it on puts the scheduler into use; pending or stale quota delegates to CPA as usual. Turning it off stops the scheduler and quota worker and may remove the monitor page. A legacy shadow preview is migrated with `enabled: false` and its `mode` setting removed, so upgrading does not activate routing. Keep the prior native library and a protected backup.

## Before a rollout

1. Confirm CPA 8.1.0, management access, native library architecture, existing scheduler plugins, and current priorities. Do not change account tiers for this plugin.
2. Run `make test`, `make build`, and the isolated `make integration-test` first.
3. Store a mode-0600 configuration backup outside Git. Record its SHA256 and the plugin artifact SHA256. Do not put OAuth material, API keys, or management secrets in project files or reports.
4. If CPA uses `requests.proxy-url`, copy that value to this plugin's `proxy_url` without exposing it in logs. Per-account settings take precedence.

## Free accounts

The enabled plugin excludes provider-confirmed Free accounts from automatic, exclusively Codex scheduling and from warmup. This is not a CPA-wide credential block: explicit pins and mixed-provider requests still follow CPA. Plan detection uses a successful provider quota read, never a filename. Until the provider reports a plan, existing routing policy applies. A transient quota error can leave a known plan cached for the same credential; a replacement or a new observation can change it. Non-Free accounts still use the same priority and reset order.

## Optional Codex warmup

Warmup is **off by default**. It does not change routing order. A warmup is a real Codex request that asks for a short reply. It uses quota and does not check credit balances or redeem reset credits. Enable it only when you are comfortable sending those requests to your accounts. Free, disabled, cooling-down, or out-of-quota accounts are skipped. Use only on a standalone CPA with the loopback management API. Do not run another warmer for the same accounts.

On Linux/macOS, provision a dedicated local state directory owned by the CPA user, mode `0700`. Create `warmup-attempts.lock` (empty) and `warmup-attempts.json` (initially `{}`) with mode `0600` **only on first setup**. Add `cpa-management.key`, mode `0600`, containing the existing CPA management bearer key, not its hash. Keep these files and the automatically created `warmup-cycles.json`, `warmup-retries.json` and `warmup-upgrade.json` across updates; never restore older state over newer state. Invalid or locked state pauses warmup, not routing. Warmup is not supported on Windows. Reconfigure after replacing the key file.

Set `warmup_cpa_url` to the numeric loopback origin, `warmup_state_dir` to the absolute state directory, and enable `warmup_after_reset`. The default `warmup_model` is **GPT-6 Luna** (`gpt-6-luna`). The local management key is used only for read-only account, model, and in-flight checks. The small upstream request uses the exact Codex OAuth credential and the same outbound proxy policy as quota polling, with no redirects or fallback. Warmup identifies a member by the selected workspace and user in the access token, not by email or filename. Different users in one workspace warm up separately. Missing, mismatched or duplicate identities are skipped without affecting routing. If CPA uses a global proxy, set the existing plugin `proxy_url` to match it. Weekly routing options remain independent. See [transport verification](warmup-feasibility.md).

The worker remembers each confirmed five-hour deadline across restarts, even when it cannot warm up immediately. It sends one warmup after two fresh checks show the timer is idle and quota is usable. If weekly quota is exhausted, it waits and checks again when quota returns. A verified weekly recovery is also a fallback when there was no known five-hour deadline. For an already-idle account with only an old attempt on record, one durable catch-up is allowed after at least five hours and 20 minutes without a recent attempt. If the timer still does not start, no further catch-up is sent without a newly confirmed boundary. The worker defers while CPA reports normal work in flight; checking does not lock out arriving user traffic. Only quota readings showing a stable new timer confirm warmup.

When upgrading from a version that recorded attempts by workspace, the worker keeps the old records. The first time it checks a ready candidate against an old record, it saves a wait of five hours and 20 minutes for that workspace. An old record does not say which member was warmed or when the request was sent. The wait survives restart. It does not block newer member history when the worker has a newer member attempt and independently observed a later fixed timer end or now sees that timer is idle. Afterward, members are checked separately as usual. If rolling back to a workspace-keyed build, disable warmup first and leave it off while that build is running; it cannot see the newer per-member claims. Do not roll back the state files.

A standard uncertain result can be retried once, 10–20 minutes after dispatch, if two fresh readings taken after the wait prove the timer is still idle. Refusals, active timers and ineligible accounts do not retry. Migration catch-up and weekly-only recovery never retry. Each attempt or retry slot is saved before dispatch; a restart does not replay it.

## Legacy v0.1.x shadow-first canary

The following shadow-specific steps apply only to published v0.1.x. For 0.2.0, verify the build on a disposable CPA first, then explicitly enable the plugin when ready. `tests/live_canary.py` targets the enable/disable candidate.

For the published Linux release, place `quota-first-router.so` as a regular file in the resolved platform plugin directory, then configure it with `enabled: true`, `priority: 100`, `mode: shadow`. Use the existing management config API (or the dashboard plugin config editor). Verify `registered` and `effective_enabled` in the plugins list and authenticated status; do not assume a file copy loaded it. Existing plugin settings must be preserved.

Wait for trustworthy quota snapshots. Check every enabled Codex account: five-hour utilization/reset, long-window quota, errors and freshness. Do not infer correct behavior from a status endpoint existing. Send a minimal normal Codex request and check that `last_decision` proposes the nearest reset in the highest usable tier, while shadow mode changes no actual choice. Compare with an independently computed snapshot order. Existing traffic may update `last_decision`; use an isolated canary instance if request attribution is ambiguous.

## Active canary gate

Only proceed after shadow evidence is correct. PATCH config with `{"mode":"active"}`. Wait for its mode and refreshed snapshots, then send a minimal request. Observe the account actually selected through CPA's request usage records; compare it to the proposal and current host cooldown/eligibility state. Do not deliberately exhaust real accounts. A small number of failover attempts is acceptable if the host reports a real failure; stop repeated attempts if all accounts cannot serve the canary model.

Run a real-account canary only with the operator's authorization. It can consume a small amount of model quota. The optional tests/live_canary.py requires an already installed library, explicit configuration/environment/database paths and an authorization flag; it never copies a library over a potentially mapped artifact and is never run by public CI.

## Rollback

PATCH `/v0/management/plugins/quota-first-router/enabled` with `{"enabled":false}`. Verify `effective_enabled` is false and ordinary routing works again. This restores existing CPA routing without changing tiers or interrupting running requests. Keep the plugin installed but disabled after a canary unless an ongoing active deployment was explicitly requested. Confirm account priority/disabled fields remain unchanged; token refreshes performed by CPA itself are not routing changes.

If full config restoration is needed, reconcile unrelated concurrent edits first; never overwrite newer user changes blindly. Prefer disabling/removing only this plugin's config entry. Replace native artifacts only while unloaded. Do not kill the shared proxy to perform routine rollback.

## Candidate platform limits

Version 0.1.2 has six archives using `.so` (Linux), `.dylib` (Darwin), and `.dll` (Windows). All six passed matching native CPA/store/routing acceptance; actual publication and protected rollout state is in release-status.md. Follow [platform-support.md](platform-support.md) for exact packages, pinned tools, runtime limits and disposable-native tests. Never treat a valid header/export as proof of loadability. Native CA fixtures must not be run on a personal/shared macOS or Windows machine. Monitoring is deferred.

## Native version upgrades

Disabling a plugin does not prove its native library has been unmapped. Never overwrite a file CPA may still have mapped. The store installer can report a loaded-artifact lock; do not bypass it by copying onto that path.

The verified 0.1.0 → 0.1.1 live upgrade used a separately checksum-verified release extracted into a **new regular file**, `quota-first-router-v0.1.1.so`, in the same platform directory. CPA 8.1.0's plugin config `store.version` was set to `0.1.1` (with matching repository/id/release-tag metadata), along with explicit shadow mode. CPA selected that versioned artifact. Verify the management listing's actual path, registered/effective-enabled fields, status version, and loaded file hash before active use. Preserve all other plugin configuration. Keep previous files and protected backups for rollback; changing desired version back is a separate controlled rollout, not permission to overwrite either file.

This upgrade path was tested against CPA 8.1.0 only. For other hosts use their supported lifecycle/install procedure. A disposable test-host restart for same-version reinstall is not evidence that restarting shared production is required or safe.

## Failure behavior

- Missing/stale quota in the highest usable tier: normal CPA fallback, not a lower-tier guess.
- Fresh quota exhaustion: excluded for that selection; lower tiers can become usable. All observed accounts exhausted: normal host no-capacity result.
- 401/403 during quota polling: discard the snapshot. Do not refresh tokens independently or mark the account permanently disabled.
- Other quota errors: keep the previous success until it ages out and use bounded exponential backoff plus Retry-After.
- Past reset: refresh, not assumed quota restoration; another exhausted window still blocks.
- Account removed/disabled or credential identity changed: invalidate/reconcile cached state; CPA filters current request candidates immediately.
- Unsupported custom base URL/proxy format: report a fixed redacted error and delegate; never silently connect around it.
- Another higher-priority scheduler: CPA 8.1.0 invokes that scheduler instead; this plugin's decision counters remain unchanged. Plugin priority and account tier priority are separate.

## Adding Claude later

Implement a Claude credential/quota adapter with separate polling/auth headers and quota fixtures. Keep the Codex-only request guard until Claude-specific selection and real-host isolation tests pass. Do not combine providers' tier pools or compare unrelated model limits.
