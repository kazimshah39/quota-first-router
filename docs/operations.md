# Operation and rollback

## Monitor and routing

Use the [monitor guide](monitor.md) for the account labels, filters and examples. **Enabled** runs the scheduler and quota worker. Disabling the plugin also stops automatic recovery and warmup and can remove the monitor. Keep the current switch position across upgrades.

## Before a rollout

1. Confirm the [matched CPA build](../host/README.md), management access, native library architecture, existing scheduler plugins, and current priorities. Do not change account tiers for this plugin.
2. Run `make test`, `make build`, and the isolated `make integration-test` first.
3. Store a mode-0600 configuration backup outside Git. Record its SHA256 and the plugin artifact SHA256. Do not put OAuth material, API keys, or management secrets in project files or reports.
4. If CPA uses `requests.proxy-url`, copy that value to this plugin's `proxy_url` without exposing it in logs. Per-account settings take precedence.

## Free accounts

The enabled plugin excludes provider-confirmed Free accounts from automatic, exclusively Codex scheduling and from warmup. This is not a CPA-wide credential block: explicit pins and mixed-provider requests still follow CPA. Plan detection uses a successful provider quota read, never a filename. Until the provider reports a plan, existing routing policy applies. A transient quota error can leave a known plan cached for the same credential; a replacement or a new observation can change it. Smart Routing considers all usable non-Free candidates that CPA offers.

A reload can reuse short-lived **negative** evidence from `startup-restrictions.json` under the private lock. It stores digests, an opaque index, timestamps and either Free or a fully used, confirmed account-wide five-hour or weekly window. Stored restrictions expire at the earlier of the reset, max age or five minutes after the original read. The worker first verifies the current roster, account, token and member. Until then, unknown accounts remain unknown. A new provider reading takes precedence. Pins and recovery trials do not use these stored restrictions. The first upgrade from a version without this file must collect its own readings. No cached record grants eligibility.

## Smart Routing

Set `routing_strategy` in CPA plugin configuration to `smart` (default) or `earliest_reset`. Earliest Reset orders Codex accounts by the nearest confirmed active five-hour or weekly reset, without forecasts; idle five-hour timers do not count. Pins, manual priority, capacity, recovery and close-call affinity still apply. Claude routing is unchanged. The monitor shows the active strategy but has no strategy setting.

Apply the [activity patch](../host/README.md) and configure the loopback connection described below. Warmup can stay off. Enable CPA usage statistics for execution totals and demand estimates. The obsolete routing mode and weekly preference keys no longer affect selection. **Manual priority** remains available. No extra quota requests or model calls are required.

- The quota worker checks a host epoch, per-member admission sequence and activity count. Unknown identity, missing coverage, an error or a changed window means no new rate evidence. It waits three minutes after local activity or startup. Polls must be 20 seconds to three minutes apart and no farther apart than max age. Use one minute. A quota drop can also be a delayed provider update; it never identifies another user.
- Separate five-hour and weekly estimates use 5/15/60-minute exponential smoothing. Two drops totaling at least three percentage points are required. Confidence fades after five minutes without a drop and the signal expires after 15. Hourly numeric summaries (up to 1,000 hashed members) persist in private `smart-profiles.json` when the state lock is held. Three days of observations can adjust a rate slightly, never create one. The live 200-decision view, reservations and current usage counters restart on reload. The separate routing journal below is diagnostic only.
- With evidence, the worker compares up to 12 urgent candidates across 32 reproducible scenarios in five-minute steps. The horizon starts at 60 minutes and extends to cover nearby five-hour resets, weekly resets and estimated exhaustion, plus 15 minutes where possible (120 minutes maximum). For example, a 61-minute reset and 75-minute exhaustion get a 90-minute simulation. It estimates how many typical requests the pool can serve after each first pick. Recent completed token counts and observed quota costs estimate typical size; cold-start costs are assumptions, not provider rates. The goal is more useful tokens at the current workload mix, not longer replies. This approximation cannot promise an optimal choice. A missing, old or replaced plan falls back to real deadlines.
- Among choices with room, the router treats a difference of at most 0.125 typical requests from the best simulated outcome as small. Compare deadlines against the earliest in that group, not against each other in a chain. The allowance for a close decision is 25% of the time to that deadline, capped at 15 minutes. Within this band prefer faster observed depletion when it is expected to empty a window before the next reset. This never overrides an explicit choice or makes a blocked account eligible. **Routing activity** compares the top two eligible accounts as of the pick, not the current quota bars.
- Pending selections with IDs reserve estimated capacity for up to five minutes. Successful callbacks keep the reservation until a new poll or two minutes, failures release it. Reservations change order, never eligibility. Among otherwise comparable choices with equal depletion pressure, the previous automatic pick for that model (under two minutes old) can win if within two minutes of the first deadline and inside the close band. This also applies without a forecast. No stability preference applies when the first deadline is five minutes away or closer. Manual picks and caller pins do not set a new automatic preference.
- A 502, 503 or 504 matched to a pending selection gives other eligible accounts with equivalent capacity preference for that model for up to 60 seconds. A later success can clear the preference sooner. This is not a cooldown. A sole usable account can still serve; explicit choices take precedence. All inference and cooldown checks remain with CPA. With only known excluded candidates on a normal Codex request, end the empty round rather than asking CPA to try the same empty set repeatedly. Unknown eligibility, pins, mixed providers and recovery trials do not trigger that shortcut.

## Private routing history

Open **Routing activity → Routing history** or use management-authenticated `GET /v0/management/plugins/quota-first-router/history`. Pages contain up to 50 events, newest first. Pass `?before=<next_before>` for older events. The summary and `by_account` cover the retained period, not just the page. `accounts` resolves references against the current roster. Count cached input as part of input. The router never reads prompts or sends requests to populate this report.

Early refill events are separate from scheduled window expiries and unused quota metrics. An early refill requires two fresh readings; a deadline change alone is not enough. For example, 94% used → 0% used may confirm a refill before the scheduled reset. Detection is held in memory and only adds a history event; it does not change routing. The event time is the router's observation time, not the provider's refill time. A count of other distinct members confirmed in the same window in the prior 10 minutes is context, not proof of a provider-wide refill.

Pick and no-pick events can include per-account evidence and a truncation marker. Reset demand samples picks, not no-pick events, across models in the 15 minutes before reset (excluding the reset instant); eligible includes selected, and partial evidence is marked. These samples do not establish exact unused quota, waste, or why CPA did not offer an account. Delivery events are separate Combo stream observations, not proof of client receipt or new usage. After a capacity pass-over, Smart Routing may prefer another viable option for the same model for up to 60 seconds while a quota window has less room than the larger of pending selections or reported active work, plus two typical requests. The preference ends sooner if room recovers or the account or reset window changes; this is not a block, and an impending reset can take precedence.

With the private state lock, the worker saves changed blocks of 512 events atomically in `routing-NNN.json` every 30 seconds and on orderly shutdown. Retention is seven days or 65,536 events, whichever comes first. Without storage, history stays in memory (4,096 events). A crash may lose the latest batch. `dropped` counts early capacity evictions; `storage_error` flags incomplete persistence. The files contain timestamps, model labels, pseudonymous account, selection and request references, counts and routing evidence, not login secrets or raw failures. Protect this directory like the existing recovery state.

Switches compare successive selected accounts per model within one plugin run. `not_offered` means the previous account was absent, not proof of a particular cooldown. No-pick events count scheduler calls, not failed HTTP requests. A failover is a reported success on another account after a failure on the same trace within ten minutes. CPA execution records do not prove final stream delivery. Check CPA Request Events for its reported outcomes; they do not prove what the client received. Reset samples compare consecutive checks of the same used window across its deadline, at most three minutes apart. The last observed percentage left may still be consumed before reset. Do not sum percentages across plans or interpret them as proven waste or extra tokens saved.

## Automatic quota recovery

The first regular Codex quota observation checks host support. If CPA returns HTTP 404 or 405 on `/v8/management/routing/codex-quota`, the router stops sending observations for this connection. Standard quota reads and scheduling continue, but host-assisted recovery is unavailable. After upgrading the host, reload the plugin to check again. Authentication failures and temporary service errors do not disable the endpoint.

Configure the matched standalone CPA's numeric loopback origin in `warmup_cpa_url` and an absolute private directory in `warmup_state_dir`. On Linux/macOS use mode 0700, owned by the service user. Put the existing management bearer key (not its hash) in `cpa-management.key`, mode 0600. Reconfigure after changing the key. These settings are shared with warmup; recovery works with warmup off. If management is unreachable, the scheduler keeps working but no new trial is authorized. Use the default one-minute poll interval: the two observations must be at least 45 seconds apart and less than two minutes apart. Slow polls or a longer configured interval may leave the hold in place.

For a structured Codex account limit, CPA matches the original 300-minute or 10,080-minute window, deadline and exact workspace member. A moved date alone does not count. The same allowance must have room again, and the other reported limits must be usable. Generic throttling, billing, authentication and forced blocks are not refill signals. For example, a healthy five-hour bar does not override an exhausted weekly bar.

With fill-first or round-robin and session affinity off, CPA can offer a recovered account to this scheduler for a normal unpinned request. Only the usual winner can try. While that attempt runs, other requests can use other accounts. A completed response releases the original quota layer, preserving independent model blocks. A refusal, cancellation or incomplete stream does not clear it or allow another attempt on the same evidence. CPA retains its normal failover rules. No probe, manual verification or credit is part of automatic recovery.

Manual redemption is separate. Opening the dialog only checks credits. **Use 1 reset credit** confirms the exact login and earliest eligible credit. The router checks that account immediately. After a confirmed reset, if the same credential still reports exhausted quota, it schedules up to four more quota reads (3, 7, 15 and 25 seconds apart, within one minute). Errors end the extra checks and respect normal backoff. The router never repeats the redemption. Only a confirmed redemption plus a fresh usable reading can remove the same unchanged quota hold; the pre-reset guard is sent at most once. No broad cooldown reset is used.

## Manual priority

Requires the matched CPA and [recovery setup](#automatic-quota-recovery) on Linux or macOS. Warmup need not be enabled. The plugin creates a private `manual-priority.json.lock` and saves a single choice atomically in `manual-priority.json` in the same directory, separate from the warmup journal. Keep that directory local to one router. If the lock or connection is unavailable, do not assume the preference is active. Never restore an old choice over a newer one.

Use the pin on an eligible row to set or replace the router-wide preference. **Resume automatic** clears it. After reload, only fresh matching quota and CPA evidence can activate it. If the account is missing while CPA loads its list, the restored choice can stay paused for up to two minutes from the first successful account-list check; expiry is not extended. For example, B can resume priority if it appears and is verified during that wait, but only until its original expiry. A confirmed mismatch or disablement ends it, as do a matching structured account-limit 429, five-hour or weekly exhaustion, a confirmed new five-hour window, expiry, sign-in required, Free, removal or replacement. A transient failure or missing model does not. See the [monitor guide](monitor.md#manual-priority).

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

- Missing/stale quota: prefer known usable accounts, otherwise delegate to CPA.
- Fresh quota exhaustion: excluded for that selection; other eligible accounts can still be used. All observed accounts exhausted: normal host no-capacity result.
- 401/403 during quota polling: discard the snapshot. Do not refresh tokens independently or mark the account permanently disabled. After five consecutive Codex authorization failures (HTTP 401), if CPA also requires sign-in, the router checks that login hourly. A changed credential file or login ID triggers a new check on the next roster scan.
- Other quota errors: keep the previous success until it ages out and use bounded exponential backoff plus Retry-After.
- Past reset: refresh, not assumed quota restoration; another exhausted window still blocks.
- Account removed/disabled or credential identity changed: invalidate/reconcile cached state; CPA filters current request candidates immediately.
- Unsupported custom base URL/proxy format: report a fixed redacted error and delegate; never silently connect around it.
- Another higher-priority scheduler can handle a request before this plugin sees it. Plugin priority and account tier priority are separate.

## Claude routing

With the plugin enabled, requests that only Claude can serve are picked by the plugin. No new settings are needed. Codex behavior is unchanged, and mixed-provider requests stay with CPA.

- Each enabled Claude login is read every 5 minutes, one at a time, and 5 seconds after a known reset. Rate-limit headers on Claude replies update the reading in between. Errors back off from 5 minutes up to 1 hour and respect Retry-After. The plugin never refreshes tokens. It reads only the unified rate-limit headers.
- Caller pins are left to CPA. Then comes manual priority, then usable accounts by earliest weekly reset. If only unknown or used-up accounts remain, CPA decides with known used-up ones excluded. If every account is used up, CPA decides with no exclusions.
- CPA priority numbers do not order Claude logins while the plugin is enabled.
- The Claude manual priority is saved in the private `claude-priority.json` in `warmup_state_dir`, separate from the Codex `manual-priority.json`. It is written the same private way. Use **Resume automatic** to clear it.
- Claude has no warmup, forecasts or reset credits.
- For example, A’s week resets tomorrow and B’s in five days: A is used first.

### Preview rollback

Use the previous verified library and change only the router version pin. Check the loaded version, account readings and unrelated settings. Preserve both providers’ private state. Rolling back to another Claude-capable preview does not disable Claude routing.
