# Operation and rollback

## Monitor and routing

Use the [monitor guide](monitor.md) for the account labels, filters and examples. **Enabled** runs the scheduler and quota worker. Disabling the plugin also stops automatic recovery and warmup and can remove the monitor. Keep the current switch position across upgrades.

## Before a rollout

1. Confirm the [matched CPA 8.1.13 build](../host/README.md), management access, native library architecture, existing scheduler plugins, and current priorities. Do not change account tiers for this plugin.
2. Run `make test`, `make build`, and the isolated `make integration-test` first.
3. Store a mode-0600 configuration backup outside Git. Record its SHA256 and the plugin artifact SHA256. Do not put OAuth material, API keys, or management secrets in project files or reports.
4. If CPA uses `requests.proxy-url`, copy that value to this plugin's `proxy_url` without exposing it in logs. Per-account settings take precedence.

## Free accounts

The enabled plugin excludes provider-confirmed Free accounts from automatic, exclusively Codex scheduling and from warmup. This is not a CPA-wide credential block: explicit pins and mixed-provider requests still follow CPA. Plan detection uses a successful provider quota read, never a filename. Until the provider reports a plan, existing routing policy applies. A transient quota error can leave a known plan cached for the same credential; a replacement or a new observation can change it. Non-Free accounts still use the same priority and reset order.

## Automatic quota recovery

Configure the matched standalone CPA's numeric loopback origin in `warmup_cpa_url` and an absolute private directory in `warmup_state_dir`. On Linux/macOS use mode 0700, owned by the service user. Put the existing management bearer key (not its hash) in `cpa-management.key`, mode 0600. Reconfigure after changing the key. These settings are shared with warmup; recovery works with warmup off. If management is unreachable, the scheduler keeps working but no new trial is authorized. Use the default one-minute poll interval: the two observations must be at least 45 seconds apart and less than two minutes apart. Slow polls or a longer configured interval may leave the hold in place.

For a structured Codex account limit, CPA matches the original 300-minute or 10,080-minute window, deadline and exact workspace member. A moved date alone does not count. The same allowance must have room again, and the other reported limits must be usable. Generic throttling, billing, authentication and forced blocks are not refill signals. For example, a healthy five-hour bar does not override an exhausted weekly bar.

With fill-first or round-robin and session affinity off, CPA can offer a recovered account to this scheduler for a normal unpinned request. Only the usual winner can try. While that attempt runs, other requests can use other accounts. A completed response releases the original quota layer, preserving independent model blocks. A refusal, cancellation or incomplete stream does not clear it or allow another attempt on the same evidence. CPA retains its normal failover rules. No probe, manual verification or credit is part of automatic recovery.

Manual redemption is separate. Opening the dialog only checks credits. **Use 1 reset credit** confirms the exact login and earliest eligible credit. The router checks the result with a targeted quota read. Only a confirmed redemption plus restored capacity can remove the same unchanged quota hold. No broad cooldown reset is used.

## Manual priority

Requires the matched CPA and [recovery setup](#automatic-quota-recovery) on Linux or macOS. Warmup need not be enabled. The plugin creates a private `manual-priority.json.lock` and saves a single choice atomically in `manual-priority.json` in the same directory, separate from the warmup journal. Keep that directory local to one router. If the lock or connection is unavailable, do not assume the preference is active. Never restore an old choice over a newer one.

Use the pin on an eligible row to set or replace the router-wide preference. **Resume automatic** clears it. Mode changes do not change the selected member or extend its timer. After reload, only fresh matching quota and CPA evidence can activate it. A matching structured account-limit 429, five-hour or weekly exhaustion, a confirmed new five-hour window, expiry, sign-in required, Free, disablement, removal or replacement ends it. A transient failure or missing model does not. See the [monitor guide](monitor.md#manual-priority).

## Optional Codex warmup

Warmup is **off by default** and spends real quota. Use a single worker for a set of accounts. In the same private directory, create an empty `warmup-attempts.lock` and a `warmup-journal.json` containing `{}`, both mode 0600, **only on first setup**. Missing, invalid or locked state pauses warmup. Preserve the journal across upgrades; never replace newer attempts with older state. The worker has no old-format reader. Migrate previous member claims offline with CPA stopped before switching builds. Warmup is not supported on Windows.

Enable `warmup_after_reset` only if desired. The default `warmup_model` is GPT-6 Luna (`gpt-6-luna`). Two fresh readings must show zero use and a five-hour deadline moving with the clock. A fixed deadline is active even at zero. Startup, early refills and scheduled resets use the same check. Weekly recovery or time since the last attempt alone never starts warmup. The account must have usable quota, a supported model and an unambiguous workspace and user. Free, disabled and cooling accounts are skipped. No paid credit balance is required.

CPA grants a short window only for the exact idle member. At both checks, a past quota deadline alone is not a block, even if the stored account status still says unavailable. An active restriction still wins. After three consecutive failed CPA checks, verify the management connection and account status. The worker retries automatically without consuming a claim for a failed check. Existing work wins. Other accounts continue. New unpinned traffic for the warming account waits at most three seconds total across retries, not for later quota confirmation. The worker saves the claim before committing the grant. Provably unsent work may return it. Only an uncertain send can retry once, 10–20 minutes later, after two new eligible readings following the wait. A reply or refusal consumes the slot until an active timer is seen and a new idle episode begins. See [transport checks](warmup-feasibility.md).

## Codex routing diagnostics

CPA logs `quota-first-router: codex pick` when the router sees a Codex-only scheduling decision, and `quota-first-router: codex usage` when CPA sends a Codex usage record for a request with an identifiable HTTP trace. Match records by `selection_id`; use `trace_id` to link them to the HTTP request or a Combo Access summary. A pick alone is not proof of execution. Built-in picks and aborted attempts may not have both records. `cpa_ttft_ms` is CPA's upstream usage measurement, not the time the client received useful output.

The `account` fingerprint is shared by pick and usage logs in the same loaded instance and changes on reload. Logs do not include raw account IDs, keys, prompts, output, or upstream error bodies. Usage logging requires CPA usage statistics and delivery to the plugin.

## Rollback

PATCH `/v0/management/plugins/quota-first-router/enabled` with `{"enabled":false}`. Verify `effective_enabled` is false and ordinary routing works again. This restores existing CPA routing without changing tiers or interrupting running requests. Keep the plugin installed but disabled after a canary unless an ongoing active deployment was explicitly requested. Confirm account priority/disabled fields remain unchanged; token refreshes performed by CPA itself are not routing changes.

If full config restoration is needed, reconcile unrelated concurrent edits first; never overwrite newer user changes blindly. Prefer disabling/removing only this plugin's config entry. Replace native artifacts only while unloaded. Do not kill the shared proxy to perform routine rollback.

## Native version upgrades

Use a new versioned regular file. Disabling a plugin does not unmap its library. Keep the previous host and plugin together outside CPA's startup cleanup path. Preserve the configured enabled state, wait for quiet traffic before restarting and verify the selected path, hashes, active holds, account flags and other plugins. If cooldown persistence is off, take a verified native checkpoint before stopping; a restart that drops a hold is not proof of recovery. Keep an untouched copy of the stopped checkpoint outside the auth directory. The matched host keeps restored, timed Codex restrictions while waiting for a model missing from the startup catalog. Older hosts may drop those restrictions when rewriting the checkpoint. Compare each account and model deadline after the live catalog loads. Do not reload an old snapshot over newer traffic or a completed recovery. Restore the original persistence setting and remove temporary checkpoint files after verification. During rollback, carry forward any newer warmup attempts before starting the old worker. See [platform support](platform-support.md) for separate release checks.

## Failure behavior

- Tier priority with missing/stale quota in the highest usable tier: normal CPA fallback, not a lower-tier guess.
- Fresh quota exhaustion: excluded for that selection; lower tiers can become usable. All observed accounts exhausted: normal host no-capacity result.
- 401/403 during quota polling: discard the snapshot. Do not refresh tokens independently or mark the account permanently disabled.
- Other quota errors: keep the previous success until it ages out and use bounded exponential backoff plus Retry-After.
- Past reset: refresh, not assumed quota restoration; another exhausted window still blocks.
- Account removed/disabled or credential identity changed: invalidate/reconcile cached state; CPA filters current request candidates immediately.
- Unsupported custom base URL/proxy format: report a fixed redacted error and delegate; never silently connect around it.
- Another higher-priority scheduler can handle a request before this plugin sees it. Plugin priority and account tier priority are separate.

## Adding Claude later

Implement a Claude credential/quota adapter with separate polling/auth headers and quota fixtures. Keep the Codex-only request guard until Claude-specific selection and real-host isolation tests pass. Do not combine providers' tier pools or compare unrelated model limits.
