# Routing and health monitor

This page shows cached quota and **scheduler decisions**, not actual served accounts, request success, token/cost analytics or a permanent queue. CPA can retry after a scheduler choice; concurrent traffic replaces the global latest choice. Use host Request Events/Logs for actual outcomes.

## Open and authenticate

In compatible Oh My CPA, choose **Plugins → Quota First Router**. CPA registers its menu at `/v0/resource/plugins/quota-first-router/monitor`. The same path can be opened directly in CPA. OMC v0.4.13 embedding and standalone CPA 8.1.0 were browser-tested on Linux Chrome with synthetic accounts.

HTML/CSS/JS resources are public but generic and contain no diagnostics. The account snapshot comes from management-authenticated `GET /v0/management/plugins/quota-first-router/monitor`. The existing authenticated `/status` schema is preserved. Existing supported same-origin host credentials can be reused; no key is placed in assets/URLs/logs or newly persisted. Direct/fallback entry keeps the entered management key in memory for this page only. **Forget key** clears all displayed private account/model/history details; 401/403 clears them and stops retries until login. It does not log out the parent host or delete that host's saved login. Never paste credentials into URL parameters. Host-stored login remains governed by the host.

## Read the page

Open **How it works** beside **Account quota** for a short guide with examples. It explains routing modes, manual and weekly reset priority, the **Selected** badge, filters, recovery, warmup, refresh timing, and settings. The help ships with the same plugin build as the dashboard. **Last read** shows the most recent successful quota check across the monitored accounts. Open **Routing activity** to see **Next attempt**, the earliest scheduled check. Neither changes when you filter accounts.

- **Fresh:** the count shows how many accounts have recent quota readings. It does not prove requests succeed. Accounts may still be exhausted.
- **Checking quota…:** the first readings are not yet available. **No Codex accounts discovered** means no eligible accounts are in the cache.
- **Needs attention:** stale or incomplete data, a quota check error or truncated coverage. **Account list unavailable** means CPA’s account list could not be read. **Quota checks failed** means the background worker failed; check the host logs and reload through Plugin management.
- **Weekly reset priority:** the header shows the configured window when enabled, for example **Weekly priority 12h**. For automatic Codex-only selections, the earliest confirmed future weekly reset within the configured window (12 hours by default) wins among usable accounts. A reset exactly at the cutoff counts. If weekly times tie, compare those accounts using the routing mode. If none qualifies, use the mode for the whole eligible set. Change `weekly_reset_priority` and `weekly_reset_priority_hours` (1–48 whole hours) in Quota First Router settings under **Plugin management**. The switch is off by default and independent of warmup; the number is used only when the switch is on.
- **Account order:** Both modes show Tier 1 first, then Tier 2 and so on, highest priority first. Within each tier, the list follows the saved order from Oh My CPA’s Routing page, or alphabetical order if unavailable. Filters do not renumber tiers. **Earliest reset** hides numeric priorities and still compares reset times across all tiers. Quota updates and scheduler picks do not reorder rows; **Selected** highlights the latest pick for the model shown. Caller request pins, model eligibility, cooldowns, and retries are host-owned.
- **Account filters:** **All** shows every observed account, including unknown or stale quota. **Available** shows non-Free accounts with usable observed quota; it is not a promise of model eligibility or immediate service. **Exhausted** shows non-Free accounts with a confirmed general or selected-model quota block. **Free** shows provider-confirmed Free accounts, excluded from automatic routing and warmup. Counts reflect the current search and model context. Switching filters never fetches anything.
- **After renewal:** Free rows hide routing and warmup notices. Quota checks continue. For example, when a check reports Plus after renewal, the Free exclusion ends automatically. The account keeps its routing priority. Model restrictions can still apply.
- **Account titles and plans:** titles use the email reported by CPA when available; `@googlemail.com` displays as `@gmail.com` without changing the credential. The row shows the subscription reported by quota data, such as Plus or Free, when known. The configured numeric priority is separate from the subscription.
- **Quota bars:** each account row shows the percentage **left**, not used, with its reset countdown. Compare **5h quota left** and **Weekly left** down the list. The label below each bar identifies the limit: **5 hours** or **Weekly**. Each **Resets in** column belongs to the quota on its left. When monthly-only accounts are present, **Week / month** covers both; monthly rows say **Monthly allowance**. On small screens, both limits sit below the account name, with time until reset on the right. Green means at least 70% left, amber at least 25%, and red below 25%, matching Oh My CPA’s Codex quota view. Muted bars show cached data when quota is stale or waiting for a reset refresh. Unknown readings display “Not reported,” not a zero bar. Reset times use Oh My CPA’s minutes, hours and days format (for example `19m` or `2d 4h`); hover over a reset time to see its exact timestamp. A red warning icon marks exhausted rows. Current polling errors and model-specific quota blocks can appear as text on the affected row. **Routing activity** combines decisions and incidents, newest first, showing six entries until expanded with **Show more**. Filters never send inference or quota requests.
- **Quota usable/exhausted/stale:** based on observed blocking windows and server time/max_age. When both five-hour and weekly limits apply, an account needs quota in both. A passed reset is **waiting for fresh quota**, not assumed replenished. A confirmed usable monthly-only allowance has no five-hour reset time.
- **Refresh/errors:** **Refresh** reloads cached data without starting a quota check. A recovered incident is historical, not a current failure.
- **Latest/recent scheduler choices:** a scheduler choice or delegation, timestamp, model and streaming status. Multiple scheduler decisions may belong to one retried request; there is no reliable per-request correlation in this API.

### Routing mode

The header shows the active routing mode by name. Change it in CPA under **Plugin management → Quota First Router → Routing mode** (`routing_mode`), not in the monitor. For new Codex-only selections, a request pinned by the caller takes precedence. Then comes **Manual priority** for the same member when CPA offers it, then optional **Weekly reset priority**, then the configured mode:

- **Tier priority** (`tier_priority`, default) checks the highest usable tier first. Within it, the nearest future five-hour reset wins. Unknown or stale quota in the highest remaining tier leaves the choice to CPA rather than skipping that tier.
- **Earliest reset** (`earliest_reset`) compares all accounts with known usable quota, regardless of tier. An active timer comes before an idle timer. Configured priority never breaks ties, even when weekly resets match. Unknown quota does not block a known usable account. If none is known usable and quota is uncertain, CPA decides.

In both modes, a confirmed future five-hour reset beats usable quota with no reset time among the accounts being compared. Exact ties use the stable account ID, not row position. The display is not a queue. For example, A has priority 20 and resets in an hour. B has priority 10 and resets in 10 minutes. With no other preference, Tier priority picks A and Earliest reset picks B. Both modes still show A’s tier first. If both have the same qualifying weekly reset, the same mode rules break the tie.

### Manual priority

Click the outline pin on an eligible account row to give it **Manual priority**. This is one router-wide preference for new selections, not a lock or a change to tiers or settings. The filled pin and the notice above the filters show the current preference. Click another pin to replace it immediately. Click the filled pin or **Resume automatic** above the filters to clear it. The notice stays visible even when search or filters hide the row.

A temporary failure or an unsupported model can send requests back to automatic routing without clearing the preference. **Temporarily falling back** means the preference is paused. Running requests are not interrupted.

The preference lasts until the observed five-hour reset, not five hours from the click. **Waiting for timer to start** means the first confirmed active five-hour window will set the end time. Priority ends early if five-hour or weekly quota runs out, a reset credit is redeemed, a replacement five-hour window is confirmed, or the account is removed, disabled, replaced, becomes Free or needs sign-in.

For example, you prefer B until 2:00. A request pinned to A still goes to A first. If only A supports the next model, **Selected** can show A while B keeps **Manual priority**. **Selected** is the plugin’s latest pick for the model shown, not proof of which account served the request. Check **Request Events** for that.

Pins use the same [local CPA connection](operations.md#automatic-quota-recovery) and private `warmup_state_dir` as recovery, but warmup can be off. A mode change or restart keeps the preference only for the same credential, member and window. If a full five hours could have passed without confirmation of an idle timer after a restart, choose the account again. The monitor only offers pins when supported. Changes use the management-authenticated `POST /v0/management/plugins/quota-first-router/manual-priority` and reload the snapshot. Ordinary usage updates keep the pin available for the same account and five-hour window. If the window, eligibility or manual choice changed, check the refreshed row and notice before trying again. The monitor does not retry a change on its own.

### Selection reasons

| Displayed reason | Meaning |
| --- | --- |
| Manual priority | The plugin picked the preferred member for this selection (`manual_priority`). This is history, not the current preference. |
| Weekly quota resets soon | Weekly reset priority is on. This usable account has the earliest confirmed weekly reset within the configured window, even if it is in a lower tier. For example, with 8 hours left, priority 10 can beat priority 20 under a 12-hour window, but not under a 6-hour window. If no account qualifies, the configured routing mode applies. |
| Earliest five-hour reset in highest usable tier | The chosen account has the earliest known five-hour reset among usable accounts in the highest usable tier. |
| Earliest five-hour reset across all tiers | Earliest reset picked the nearest confirmed five-hour reset without using configured priority. |
| Usable quota; reset time unknown | A usable account had no five-hour reset timestamp. Known future reset times rank first within the mode’s comparison group. |
| Quota unknown; delegated to CPA | In Earliest reset no eligible account was known usable and some quota was uncertain. CPA decides. |
| Unknown quota in highest usable tier; delegated to CPA | The plugin did not have enough current quota evidence in a higher tier to safely pick or descend. |
| No observed usable quota / No known usable quota | The plugin could not make a supported choice; this is not evidence of what CPA served. |
| Not exclusively Codex; delegated to CPA | The request's provider eligibility was outside this plugin's scope. |
| Quota usable / exhausted / stale / unknown | The cache permits this selection, has a known blocking limit, is too old, or has insufficient quota data, respectively. |
| Free plan excluded | The provider reported Free for the same credential. It is skipped by automatic Codex routing and warmup. |
| Account disabled / Credential changed | The host reports disabled, or the credential identity changed and the cached quota is unsafe to reuse. |
| Reset passed; waiting for fresh quota | A cached reset time passed; refresh must confirm the actual allowance. |

Polling incidents show sanitized codes such as `quota_http_503`; `credential_list_failed` means the host roster read failed, and `worker_failed` means the monitoring worker reported a failure. `Recovered` means a later quota/roster read succeeded. These codes do not report inference failures.

## When quota comes back

The bars and the **Available** filter describe quota, not whether CLIProxyAPI (CPA) will route a request. When quota is exhausted, the warning icon and reset time replace routine routing and warmup waits. Sign-in problems still appear. If quota is available but CPA still blocks the account, look for **Routing · On hold until**. A blank routing line does not guarantee service. A delay or cooldown alone does not mean a request failed.

When fresh readings show quota again, the router can check an old quota cooldown, even with warmup off. Recovery needs the matching CPA build, its numeric loopback address (`warmup_cpa_url`) and the management key in `cpa-management.key` inside the private `warmup_state_dir`. See [recovery setup](operations.md#automatic-quota-recovery). Recovery sends no test prompt and spends no reset credit. It does not change priority or bypass unrelated restrictions.

| Routing message | What it means |
| --- | --- |
| Checking recovery | The router is checking whether quota has returned. |
| Waiting for a normal request | CPA can try the account only if normal routing selects it. No extra request is sent. |
| Trying a normal request | That request is in progress. Check **Request Events** for the result. |
| On hold until … | CPA reports a wait until the time shown. The time is not a guarantee of service. |
| Checking with CPA | The hold has no current end time. |
| Sign-in required | Reconnect the account in CPA. The warning stays until CPA reports that sign-in is no longer needed, even if the current token still lets you read quota. |
| Unavailable in CPA | Check the account in CPA for other restrictions. |

For example, B has quota again at 10:00. If the next request goes to A, B waits. If B shows **On hold until 10:06**, check again then. No reset credit is needed.

## What warmup does

**Timer not started** means two fresh checks show no use and a five-hour reset that moves forward with the clock. A full bar alone is not enough. For example, at 9:00 the reset says 2:00 and at 9:01 it says 2:01. That suggests an idle timer. If it stays at 2:00, the timer is already running.

Optional warmup sends a small real request to start an idle timer. It uses quota, needs a matching CPA build and does not change routing order. It waits for usable quota and an idle account. A weekly reset alone does not trigger warmup. Different members of one workspace warm up separately; unclear or duplicate logins are skipped. **Warmup waiting · quota unavailable** can refer to the warmup model. The row does not repeat a quota warning or the same CPA cooldown.

When a quota wait ends, warmup checks the account and model again. For example, if the old wait ended at 10:00 and the timer is still idle, a normal request does not have to go first. A brief delay needs no action. After three failed checks in a row, **Warmup delayed · Check CPA access and account status** means to check the router’s connection to CPA and the account there. It retries automatically. A failed check does not send a warmup request.

If warmup starts first, a new unpinned request for that account can wait up to 3 seconds total, including retries. Other accounts and requests already running do not wait. Confirmation can take longer, but it does not hold the request.

After a warmup reply the router checks quota to confirm the timer. If the reply is uncertain, it can retry once, 10–20 minutes later, only if two new checks after the wait still show an idle timer and usable quota. A confirmed timer shows the usual countdown. **Warmup couldn’t confirm timer** does not mean routing failed.

## Codex reset credits

The reset icon under **Credits** on each eligible row shows the available count: **0** means none were reported as available; **?** means the count was not reported. Select the icon to check the latest credits for that login. The dialog lists every credit Codex reports, including used or expired ones, with its status and exact expiry when known. Available credits also show their time left. For example, if one expires in 3 days and another in 10, the first is marked **Used next**. There is one **Use 1 reset credit** button; it spends the eligible credit that expires first. Closing the dialog spends nothing.

The action is manual and separate from recovery. It does not send a warmup request, buy credits or change routing order. The plugin rechecks the credit and refreshes that account’s quota after the request. A confirmed reset does not guarantee immediate routing. If Codex does not confirm the result, check quota and credits before trying again; the plugin does not retry the reset on its own.

## Refresh and history limits

The UI fetches cached diagnostics every five seconds while visible. **Refresh** reads the cache immediately. The embedded page follows the host’s theme; the standalone page follows the browser’s preference. Hidden tabs stop automatic reads and cancel an in-flight read; returning to the page refreshes it. The router's background quota checks continue even if the page is hidden or closed. Only one read is in flight; requests have a 10s timeout and bounded backoff up to 60s. Failures retain clearly labeled stale data except authentication rejection, which clears it. UI reads do not trigger provider quota GETs, inference, settings changes or scheduler picks. By default, each account’s next check is due one minute after its last successful check finishes. A check finished at 10:00:04 is due at 10:01:04, without waiting for another 30-second account list check. Checks run one at a time, so a slow response can delay the next account. Resets can bring a check forward and errors can delay it. Default max age is 5m and timeout is 10s.

History is memory-only: up to **200 decisions**, **200 coalesced incident records**, **100 candidate/exclusion details per decision**, **1,000 account rows**, bounded labels/model quota details and **8 MiB API response**. Eviction/truncation counts are shown. If the cached view cannot fit within the response cap, the API returns 503 rather than an oversized response. Long labels are truncated; do not use the display as a unique identifier for colliding long names. Epoch/start time changes on restart/reconfiguration, clearing history/counters. No database, durable export, alerts or raw provider error bodies. Account labels may contain personal information, so access is management-only. All rendering uses text nodes, never account-provided HTML.

Both routing modes use the same plugin. Enable Quota First Router in CPA to use its scheduler; disable it to return to CPA routing and stop the worker. Disabled/unloaded plugins may lose both page and API registration. A 404 means unavailable, not confirmed disabled without host evidence. Use the host's Plugin management to check enablement/rollback. Resource CSP permits same-origin scripts/styles/connect/framing only; a new external dashboard origin is not automatically supported.

## Verification and release boundaries

Local candidate checks include Go race/unit/vet/format, offline packaging, Node controller race tests, actual CPA resource/menu/auth/routing integration, standalone and embedded Chrome checks and a five-minute concurrent monitor/routing history-rollover soak. See `docs/evidence/0.2.0/README.md` for measured results and honest pending gates.

Release packages must pass six matching native runs using the exact ZIPs. See [release status](release-status.md) for the result. The earlier v0.1.2 runs do not validate this version. Browser and warmup tests are tracked separately from the six-platform routing and monitor checks.
