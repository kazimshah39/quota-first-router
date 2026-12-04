# Routing and health monitor

This page shows cached quota and **scheduler decisions**, not actual served accounts, request success, token/cost analytics or a permanent queue. CPA can retry after a scheduler choice; concurrent traffic replaces the global latest choice. Use host Request Events/Logs for actual outcomes.

## Open and authenticate

In compatible Oh My CPA, choose **Plugins → Quota First Router**. CPA registers its menu at `/v0/resource/plugins/quota-first-router/monitor`. The same path can be opened directly in CPA. OMC v0.4.13 embedding and standalone CPA 8.1.0 were browser-tested on Linux Chrome with synthetic accounts.

HTML/CSS/JS resources are public but generic and contain no diagnostics. Private data comes only from management-authenticated `GET /v0/management/plugins/quota-first-router/monitor`. The existing authenticated `/status` schema is preserved. Existing supported same-origin host credentials can be reused; no key is placed in assets/URLs/logs or newly persisted. Direct/fallback entry keeps the entered management key in memory for this page only. **Forget key** clears all displayed private account/model/history details; 401/403 clears them and stops retries until login. It does not log out the parent host or delete that host's saved login. Never paste credentials into URL parameters. Host-stored login remains governed by the host.

## Read the page

Open **How it works** beside **Account quota** for a short guide with examples. It explains weekly reset priority and normal routing, the **Selected** badge, filters, warmup, refresh timing, and settings. The help ships with the same plugin build as the dashboard. **Last read** shows the most recent successful quota check across the monitored accounts. **Next attempt** shows the earliest scheduled check. Neither changes when you filter accounts.

- **Healthy observations:** current worker/cache coverage looks healthy, not evidence that inference succeeds. Accounts may still be exhausted.
- **Waiting for quota:** accounts are discovered but initial quota reads have not completed. **No eligible accounts:** no cached eligible Codex accounts. Neither means broken inference by itself.
- **Needs attention:** stale/unknown/reset-pending data, current polling error, roster failure or truncated account coverage. **Worker failed:** recovered panic/failure flag; check host logs and reconfigure/reload through Plugin management.
- **Weekly reset priority:** the status shows **Weekly reset priority on** with the configured hours when enabled. For new Codex-only selections, a usable account whose weekly quota resets within the configured window (12 hours by default) can go before a higher tier. If none qualifies, use the highest usable tier, then the soonest five-hour reset within that tier. Change `weekly_reset_priority` and `weekly_reset_priority_hours` (1–48 whole hours) in Quota First Router settings under **Plugin management**. The switch is off by default and independent of warmup; the number is used only when the switch is on.
- **Account order:** highest routing tier first, then the saved card order from the Oh My CPA Routing page. Standalone or when the saved order is unavailable, accounts are listed alphabetically within each tier. Filters hide cards without renumbering tiers. Quota updates and scheduler picks do not reorder cards; **Selected** highlights the latest pick for the model shown. Pinning, model eligibility, cooldowns, and retries are host-owned.
- **Account filters:** **All** shows every observed account, including unknown or stale quota. **Available** shows non-Free accounts with usable observed quota; it is not a promise of model eligibility or immediate service. **Exhausted** shows non-Free accounts with a confirmed general or selected-model quota block. **Free** shows provider-confirmed Free accounts, excluded from automatic routing and warmup. Counts reflect the current search and model context. Switching filters never fetches anything.
- **Account titles and plans:** titles use the email reported by CPA when available; `@googlemail.com` displays as `@gmail.com` without changing the credential. The card shows the subscription reported by quota data, such as Plus or Free, when known. The tier heading shows the numeric routing priority in parentheses. That priority is separate from the subscription.
- **Quota bars:** each account card shows the percentage **left**, not used, with its reset countdown. The seven-day window is labeled **Weekly**; monthly-only accounts show **Monthly allowance**. Green means at least 70% left, amber at least 25%, and red below 25%, matching Oh My CPA’s Codex quota view. Muted bars show cached data when quota is stale or waiting for a reset refresh. Unknown readings display “Not reported,” not a zero bar. Reset times use Oh My CPA’s minutes, hours and days format (for example `19m left` or `2d 4h left`); hover over a reset time to see its exact timestamp. Exhausted cards use a red border and a quota warning icon. Current polling errors and model-specific quota blocks can appear as text on the affected card. **Routing activity** combines decisions and incidents, newest first, showing six entries until expanded with **Show more**. Filters never send inference or quota requests.
- **Quota usable/exhausted/stale:** based on observed blocking windows and server time/max_age. When both five-hour and weekly limits apply, an account needs quota in both. Outside the weekly override, unknown or stale top-tier quota delegates to CPA. A passed reset is **waiting for fresh quota**, not assumed replenished. Explicit monthly-only allowance ranks after known five-hour resets within its tier.
- **Refresh/errors:** **Refresh** reloads cached data without starting a quota check. A recovered incident is historical, not a current failure.
- **Latest/recent scheduler choices:** a scheduler choice or delegation, timestamp, model and streaming status. Multiple scheduler decisions may belong to one retried request; there is no reliable per-request correlation in this API.

### Selection reasons

| Displayed reason | Meaning |
| --- | --- |
| Weekly quota resets soon | Weekly reset priority is on. This usable account has the earliest confirmed weekly reset within the configured window, even if it is in a lower tier. For example, with 8 hours left, priority 10 can beat priority 20 under a 12-hour window, but not under a 6-hour window. If no account qualifies, the normal order applies. |
| Earliest five-hour reset in highest usable tier | The chosen account has the earliest known five-hour reset among usable accounts in the highest usable tier. |
| Usable quota; reset time unknown | A usable account was chosen without a known five-hour reset, after known resets in that tier. |
| Unknown quota in highest usable tier; delegated to CPA | The plugin did not have enough current quota evidence in a higher tier to safely pick or descend. |
| No observed usable quota / No known usable quota | The plugin could not make a supported choice; this is not evidence of what CPA served. |
| Not exclusively Codex; delegated to CPA | The request's provider eligibility was outside this plugin's scope. |
| Quota usable / exhausted / stale / unknown | The cache permits this selection, has a known blocking limit, is too old, or has insufficient quota data, respectively. |
| Free plan excluded | The provider reported Free for the same credential. It is skipped by automatic Codex routing and warmup. |
| Account disabled / Credential changed | The host reports disabled, or the credential identity changed and the cached quota is unsafe to reuse. |
| Reset passed; waiting for fresh quota | A cached reset time passed; refresh must confirm the actual allowance. |

Polling incidents show sanitized codes such as `quota_http_503`; `credential_list_failed` means the host roster read failed, and `worker_failed` means the monitoring worker reported a failure. `Recovered` means a later quota/roster read succeeded. These codes do not report inference failures.

**Timer not started** means fresh quota reads showed an idle five-hour window. With warmup on, the router remembers each confirmed reset across restarts. It can send one small request after two fresh checks show the timer is still idle and the account has quota. If weekly quota is empty or normal requests are running, it waits. Different users in one workspace warm up separately. If the router can’t identify the member or finds two logins for the same member, it shows **Warmup skipped · account identity unclear**. An already-idle account with only an old attempt on record can get one catch-up. After an uncertain standard attempt, the router waits at least 10 minutes and retries only if two new readings still show an idle timer. A running timer stops the retry. Only stable quota readings confirm the timer. After an upgrade, **Warmup waiting · previous attempt before upgrade** means an old workspace record is temporarily preventing a repeat request. A confirmed warmup shows the usual countdown, with no extra success message. **Warmup couldn’t confirm timer** does not mean the account is blocked. Warmup sends a real request, uses quota, and does not change normal routing.

## Codex reset credits

The reset icon at the top of each eligible account card shows the available count: **0** means none were reported as available; **?** means the count was not reported. Select the icon to check the latest credits for that login. For example, if it shows **2**, open the dialog and confirm **Use 1 reset credit** to use the one that expires first. The dialog shows how long that credit has left, for example **This credit expires in 3 days and 2 hours.** Cancel does not spend anything.

The action is manual. It does not send a warmup request, buy credits, clear CPA cooldowns, or change the routing order. The plugin rechecks the selected credit and refreshes that account’s quota after the request. If Codex does not confirm the result, check quota and credits before trying again; the plugin does not retry on its own.

## Refresh and history limits

The UI fetches cached diagnostics every five seconds while visible. **Refresh** reads the cache immediately. The embedded page follows the host’s theme; the standalone page follows the browser’s preference. Hidden tabs stop automatic reads and cancel an in-flight read; returning to the page refreshes it. The router's background quota checks continue even if the page is hidden or closed. Only one read is in flight; requests have a 10s timeout and bounded backoff up to 60s. Failures retain clearly labeled stale data except authentication rejection, which clears it. UI reads do not trigger provider quota GETs, inference, settings changes or scheduler picks. Quota polling remains 1m, max age 5m, timeout 10s, reconciliation 30s by default.

History is memory-only: up to **200 decisions**, **200 coalesced incident records**, **100 candidate/exclusion details per decision**, **1,000 account rows**, bounded labels/model quota details and **8 MiB API response**. Eviction/truncation counts are shown. If the cached view cannot fit within the response cap, the API returns 503 rather than an oversized response. Long labels are truncated; do not use the display as a unique identifier for colliding long names. Epoch/start time changes on restart/reconfiguration, clearing history/counters. No database, durable export, alerts or raw provider error bodies. Account labels may contain personal information, so access is management-only. All rendering uses text nodes, never account-provided HTML.

There is no separate routing mode. Enable Quota First Router in CPA to use its scheduler; disable it to return to CPA routing and stop the worker. Disabled/unloaded plugins may lose both page and API registration. A 404 means unavailable, not confirmed disabled without host evidence. Use the host's Plugin management to check enablement/rollback. Resource CSP permits same-origin scripts/styles/connect/framing only; a new external dashboard origin is not automatically supported.

## Verification and release boundaries

Local candidate checks include Go race/unit/vet/format, offline packaging, Node controller race tests, actual CPA resource/menu/auth/routing integration, standalone and embedded Chrome checks and a five-minute concurrent monitor/routing history-rollover soak. See `docs/evidence/0.2.0/README.md` for measured results and honest pending gates.

Release packages must pass six matching native runs using the exact ZIPs. See [release status](release-status.md) for the result. The earlier v0.1.2 runs do not validate this version. Browser and warmup tests are tracked separately from the six-platform routing and monitor checks.
