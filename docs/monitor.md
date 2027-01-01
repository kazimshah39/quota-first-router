# Routing and health monitor

This page shows cached quota, estimates and **scheduler decisions**. A decision is not proof that a request succeeded or that the selected account served it. CPA can retry after a choice; concurrent traffic replaces the latest choice. Use **Request Events** for actual outcomes.

## Open and authenticate

In compatible Oh My CPA, choose **Plugins → Quota First Router**. CPA registers its menu at `/v0/resource/plugins/quota-first-router/monitor`. The same path can be opened directly in CPA. OMC v0.4.13 embedding and standalone CPA 8.1.0 were browser-tested on Linux Chrome with synthetic accounts.

HTML/CSS/JS resources are public but generic and contain no diagnostics. The account snapshot comes from management-authenticated `GET /v0/management/plugins/quota-first-router/monitor`. The existing authenticated `/status` schema is preserved. Existing supported same-origin host credentials can be reused; no key is placed in assets/URLs/logs or newly persisted. Direct/fallback entry keeps the entered management key in memory for this page only. **Forget key** clears all displayed private account/model/history details; 401/403 clears them and stops retries until login. It does not log out the parent host or delete that host's saved login. Never paste credentials into URL parameters. Host-stored login remains governed by the host.

## Claude and Codex

Accounts are listed in two groups, **Claude** and **Codex**. A group with no logins is hidden. Search, filters and counts cover both groups. Rows are alphabetical inside each group.

Claude accounts are picked by the account’s weekly quota: the one that resets first is used first, so it is not wasted. A tie goes to the earlier five-hour reset. An account with no known weekly reset goes last. A request pinned by the caller and your **Manual priority** still come first.

Known used-up accounts are skipped. If quota is unknown for the rest, CPA decides among them. If every Claude account is used up, CPA still decides among all of them, so the plugin never blocks a Claude request.

Claude readings come from Claude’s replies and from a check every 5 minutes, plus one shortly after a known reset. After errors the wait grows, up to an hour. CPA’s priority numbers do not order Claude accounts while the plugin is enabled. Claude rows have bars, reset timers, the plan (such as Pro or Max), a pin, errors and the used-up state. There are no estimates, reset credits or warmup for Claude. **Timer not started** on a Claude row means Claude has not reported a five-hour reset time yet.

For example, A’s week resets tomorrow and B’s in five days. Both have room, so A is picked. When A is used up, B is picked.

The reasons shown for Claude picks are **Weekly quota resets first**, **Manual priority**, **Only usable account**, **Pinned by the caller**, **Quota unknown; delegated to CPA** and **All Claude accounts look used up; CPA decided**. In **At pick**, **Weekly reset in** counts from the time of that pick.

## Read the page

The read-only strategy label describes Codex routing. Choose `routing_strategy` in CPA plugin configuration: `smart` (default) or `earliest_reset`. **Earliest Reset** prefers the nearest confirmed active five-hour or weekly reset without forecasts; idle five-hour timers do not count. For example, if A resets in one hour and B in two, A comes first. Pins, Manual priority, pending work, errors and close-call affinity still apply. Claude routing is unchanged. The monitor has no settings.

Current estimates are shown only in Smart Routing. Past pick reasons remain historical facts.

Open **How it works** beside **Account quota** for a short guide with examples. It explains Smart Routing, estimates, manual priority, the **Selected** badge, **Routing history**, filters, recovery, warmup, refresh timing, and settings. The help ships with the same plugin build as the dashboard. **Last read** shows the most recent successful quota check across the monitored accounts. Open **Routing activity** to see **Next attempt**, the earliest scheduled check. Neither changes when you filter accounts.

- **Fresh:** the count shows how many accounts have recent quota readings. It does not prove requests succeed. Accounts may still be exhausted.
- **Checking quota…:** the first readings are not yet available. **No accounts discovered** means no accounts are in the cache.
- **Needs attention:** stale or incomplete data, a quota check error or truncated coverage. **Account list unavailable** means CPA’s account list could not be read. **Quota checks failed** means the background worker failed; check the host logs and reload through Plugin management.
- **Account order:** Alphabetical by displayed account name inside the Claude and Codex groups, with account ID breaking ties. Picks, estimates, quota changes and filters never change the order. **Selected** highlights the latest pick in each group; choosing a model changes only its own group’s pick. Mixed or unsupported providers are delegated to CPA, not shown as Codex picks. The list is not a queue.
- **Account filters:** **All** shows every observed account, including unknown or stale quota. **Available** shows non-Free accounts with usable observed quota; it is not a promise of model eligibility or immediate service. **Exhausted** shows non-Free accounts with a confirmed general or selected-model quota block. **5h exhausted** and **Weekly exhausted** show non-Free accounts with that confirmed general window at 100% used or more, before its reset; an account can appear in both. Failed or stale reads and passed resets are not included; monthly-only and model-only limits are not weekly limits. **Free** shows provider-confirmed Free accounts, excluded from automatic routing and warmup. **Needs attention** shows accounts that need sign-in, are unavailable in CPA, or whose latest quota check failed, including Free accounts. Each row says why. A brief failed check can clear by itself; **Sign-in required** needs you to reconnect the account. Used-up quota and normal cooldowns are not included. For example, an account with an expired login appears here and leaves after you sign in and CPA confirms it. Counts reflect the current search and model context. Switching filters never fetches anything.
- **After renewal:** Free rows hide routine routing and warmup notices. Quota checks continue. For example, when a check reports Plus after renewal, the Free exclusion ends automatically. Model restrictions can still apply.
- **Account titles and plans:** titles use the email reported by CPA when available; `@googlemail.com` displays as `@gmail.com` without changing the credential. The row shows the subscription reported by quota data, such as Plus or Free, when known. The plan is not a routing rank.
- **Quota bars:** each account row shows the percentage **left**, not used, with its reset countdown. Compare **5h quota left** and **Weekly left** down the list. Below each bar, **Resets in** shows the time left, for example **Resets in 22m**. When monthly-only accounts are present, **Week / month** covers both; monthly rows say **Monthly allowance**. On small screens, each bar also has a quota label because the column headings are hidden. Green means at least 70% left, amber at least 25%, and red below 25%, matching Oh My CPA’s Codex quota view. Muted bars show cached data when quota is stale or waiting for a reset refresh. Unknown readings display “Not reported,” not a zero bar. Reset times use Oh My CPA’s minutes, hours and days format (for example `19m` or `2d 4h`); hover over a reset time to see its exact timestamp. A red warning icon marks exhausted rows. Current polling errors and model-specific quota blocks can appear as text on the affected row. **Routing activity** combines decisions and incidents, newest first, showing six entries until expanded with **Show more**. Filters never send inference or quota requests.
- **Quota usable/exhausted/stale:** based on observed blocking windows and server time/max_age. When both five-hour and weekly limits apply, an account needs quota in both. A passed reset is **waiting for fresh quota**, not assumed replenished. A confirmed usable monthly-only allowance has no five-hour reset time. After a restart, still-fresh Free or exhausted restrictions can carry over for the same account; a saved reading does not make an account eligible.
- **Refresh/errors:** **Refresh** reloads cached data without starting a quota check. A recovered incident is historical, not a current failure.
- **Latest/recent scheduler choices:** a scheduler choice or no pick, time, model and reason. **CPA decided** means the plugin left the choice to CPA, for example when quota was unknown. **No pick** with **No observed usable quota** means the plugin did not find usable quota. For an unpinned Codex request, the plugin can end that selection round when every offered account is known to be excluded. Unknown quota never ends the round on that basis. Multiple decisions may belong to one retried request.

### Smart Routing

Smart Routing is for Codex accounts. It is automatic. The monitor has no settings. CPA controls model eligibility, cooldowns and retries. For new Codex-only selections, a request pinned by the caller takes precedence. Next comes **Manual priority** for the same member when CPA offers it. Otherwise, Smart Routing compares eligible accounts with usable quota. Unknown quota does not block a known usable option.

For estimates, the router compares fresh readings from the same window during intervals with no reported CPA work. It uses recent demand, including token counts, to simulate lighter and heavier traffic in five-minute steps. It looks ahead 60–120 minutes to cover nearby resets and times when quota might run out. It allows for pending work and prefers a choice that could serve more requests. Active requests keep their full reservation. Completed requests still awaiting quota confirmation use measured same-window costs when recent evidence supports them; otherwise the router uses a conservative fallback.

When the choices could serve about the same amount of work, the router compares deadlines: the next real reset or an earlier estimated time to run out. Without a reliable estimate, it uses the nearest confirmed reset, whether five-hour or weekly. An idle five-hour timer does not count. A known deadline comes before an unknown one.

When the choices are otherwise equal, Codex can keep a healthy pick from the last 10 minutes for this model. Each healthy automatic pick restarts that timer. If CPA supplies a session ID and caller scope, the router remembers the choice for that caller and session. Otherwise it remembers the choice by model. Staying may help reuse cached input, but does not guarantee a cache hit. The account must be within a quarter of the time to the earliest comparable deadline, capped at 15 minutes. This preference turns off when the first deadline is in 5 minutes or less. Stronger expected gains, faster quota loss, pending work or recent errors can win instead. For example, if A was just picked and resets in 60 minutes, keep A if B resets in 55 minutes, but switch to B if it resets in 10 minutes.

After capacity pressure causes an account to be passed over, the router may prefer another viable option for the same model for up to 60 seconds. The preference lasts only while a quota window has less room than the larger of pending selections or reported active work, plus two typical requests. It ends sooner if that room recovers or the account or reset window changes. This is not a block; an impending reset can take precedence. For example, if A is tight after recent pressure and B has room, B may be preferred briefly.

A recent upstream 502, 503 or 504 makes the router prefer another eligible account for that model for 60 seconds. This is not a block: the only usable account can still be picked, and caller pins and Manual priority take precedence. Estimates change the order, never eligibility. They cannot bypass a cooldown or move a running request.

For example, A resets in 61 minutes. B could run out in 75 minutes, before its reset. With similar expected work, the router may pick B while it still has quota. If A resets in 5 minutes instead, A comes first. If B just returned a 503 for this model, the router can prefer A until that error wears off.

### Read the estimates

Open **Routing activity → Codex estimates** for current Codex estimates and learning details. For example, Learning means more readings are needed.

- **Learning** means the router needs more readings. **Quiet** means no quota use was observed, not that the account was idle. **Estimate unavailable** means there’s too little usable evidence.
- **Observed:** The quota dropped between checks with no reported CPA work. That alone cannot prove use outside CPA. **pts/hour** means percentage points per hour for the named window. For example, a drop from 80% to 76% left over an hour is 4 points per hour. This is not a token rate.
- **Est. empty at** is the estimated time the quota could run out in your local time, not a reset time or a guarantee. Confidence describes the estimate. **Reserved** counts selections the router still allows for, even if a reply arrived before the next quota check. It is not a count of active requests. Missing figures do not mean zero. The bars and filters still describe observed quota, not the forecast.

### Manual priority

Click the outline pin on an eligible account row to give it **Manual priority**. Claude and Codex each have their own choice, so two can be active at once. Each is a router-wide preference for new selections, not a lock or a settings change. The filled pin and the notice above the filters show the current preference. Click another pin to replace it immediately. Click the filled pin or that provider’s **Resume automatic** above the filters to clear it. The notice stays visible even when search or filters hide the row.

A temporary failure or an unsupported model can send requests back to automatic routing without clearing the preference. **Temporarily falling back** means the preference is paused. Running requests are not interrupted.

After a restart, a restored choice stays paused until verified. If CPA has not loaded the account yet, the choice can wait up to two minutes from the first successful account-list check. This does not extend its expiry. A confirmed mismatch, disabled account or other ending condition still clears it. For example, if B appears and is verified during that wait, priority can resume until its original expiry.

A Claude choice ends at that account’s five-hour reset, when five-hour or weekly quota is used up, or when the login is removed, disabled or replaced. If its timer has not started, the first one that starts sets the end. The rest of this section about restarts and ending is for Codex.

The preference lasts until the observed five-hour reset, not five hours from the click. **Waiting for timer to start** means the first confirmed active five-hour window will set the end time. Priority ends early if five-hour or weekly quota runs out, a reset credit is redeemed, a replacement five-hour window is confirmed, or the account is removed, disabled, replaced, becomes Free or needs sign-in.

For example, you prefer B until 2:00. A request pinned to A still goes to A first. If only A supports the next model, **Selected** can show A while B keeps **Manual priority**. **Selected** is the plugin’s latest pick in each group, not proof of which account served the request. Check **Request Events** for that.

Pins use the same [local CPA connection](operations.md#automatic-quota-recovery) and private `warmup_state_dir` as recovery, but warmup can be off. A restart keeps the preference only for the same credential, member and window. If a full five hours could have passed without confirmation of an idle timer after a restart, choose the account again. The monitor only offers pins when supported. Changes use the management-authenticated `POST /v0/management/plugins/quota-first-router/manual-priority` with the account’s `provider`, and reload the snapshot. Ordinary usage updates keep the pin available for the same account and five-hour window. If the window, eligibility or manual choice changed, check the refreshed row and notice before trying again. The monitor does not retry a change on its own.

### Recent picks

**Recent picks** counts plugin picks per provider in the latest 200 decisions, independently of search, quota and model filters. **Same-model switches** compare successive picks for the same provider and model, even when other models appear between them. **Account and model changes** compare adjacent picks for that provider when both the account and model change. These measures can overlap. No-pick decisions are skipped. For example, A on model X, A on Y, then B on X gives one same-model switch and one account and model change.

These are picks, not conversations, proof of the serving login, or cache evidence. A login does not guarantee cache reuse; switching models does not prove cache loss. The sample is limited and may omit older activity.

### Why this account?

**At pick** compares the selected account with its strongest eligible **Alternative**, if any. Look in **Routing activity**; the selected row shows a short reason. Search and quota filters only hide account rows. Choosing a model also filters picks in Routing activity. Older picks may show only a reason.

“Switched: more room for pending work” means the previous account looked too busy for another request. The comparison with the strongest alternative may show a different reason: the switch cause compares the pick with the previous account. The percentages, rates and minutes are from the time of that pick, not the current bars. **Reset in** is a scheduled refill. **Est. empty in** is a prediction, not another reset. **No reliable estimate** does not mean no one used the account. **Little room after pending work** means the router allowed for work already assigned. A **90 min simulation** means the router looked 90 minutes ahead, not that the account will last that long.

For example, B showed “Est. empty in 75 min” at 10:00. At 10:20 that pick still says 75 min. If CPA retries on A, check **Request Events** for the account that served the request.

### Selection reasons

| Displayed reason | Meaning |
| --- | --- |
| Manual priority | The plugin picked the preferred member for this selection (`manual_priority`). This is history, not the current preference. |
| Pinned by the caller | The request specified the account. This takes precedence over manual priority. |
| Only eligible account | No other account was eligible for this pick. |
| Faster quota drop in a close call | With similar expected work and close deadlines, the router tried to use quota before it ran out (`smart_outside`). |
| Expected to fit more requests | Starting here was likely to let the accounts together handle more work. |
| Nearest known reset / Estimated to run out sooner | The next real reset or an earlier predicted limit gave this account the first known deadline. |
| Account ID broke the tie | The stable account ID decided between tied choices, including when neither had a known deadline. |
| Forecast favors this account | The router considered expected demand or an earlier predicted limit (`smart_forecast`). |
| Reset fallback | The router preferred the nearest confirmed five-hour or weekly reset, using account ID if all times were unknown or tied (`smart_reset`). |
| Room for pending requests | The router allowed for work already assigned when comparing available quota (`smart_capacity`). |
| Kept the current account | The benefit of switching was too small (`smart_stable`). |
| Preferred another account after a recent upstream error | Another eligible account was picked for this model (`smart_overload`). |
| Preferred another account after recent capacity pressure | Another viable option was preferred briefly while margin was tight (`smart_recovery`, comparison basis `recovery`). |
| Quota unknown; delegated to CPA | The router could not confirm usable quota. CPA decides. |
| No observed usable quota | The plugin found no usable quota; for an unpinned Codex request, all offered accounts being known excluded can end this selection round. |
| Not only Codex or only Claude; delegated to CPA | The request's provider eligibility was outside this plugin's scope. |
| Weekly quota resets first | Claude: this account's weekly quota resets first among usable accounts (`claude_weekly_reset`). |
| Only usable account | Claude: no other offered account was known to have quota left (`claude_only`). |
| All Claude accounts look used up; CPA decided | Every Claude account was used up, so CPA chose among all of them (`claude_all_exhausted`). |
| Pinned by the caller | Claude: the caller named the account, so CPA handled it (`caller_pin`). |
| Quota usable / exhausted / stale / unknown | The cache permits this selection, has a known blocking limit, is too old, or has insufficient quota data, respectively. |
| Free plan excluded | The provider reported Free for the same credential. It is skipped by automatic Codex routing and warmup. |
| Account disabled / Credential changed | The host reports disabled, or the credential identity changed and the cached quota is unsafe to reuse. |
| Reset passed; waiting for fresh quota | A cached reset time passed; refresh must confirm the actual allowance. |

Polling incidents show sanitized codes such as `quota_http_503`; `credential_list_failed` means the host roster read failed, and `worker_failed` means the monitoring worker reported a failure. `Recovered` means a later quota/roster read succeeded. These codes do not report inference failures. **Smart Routing profile failed** with `profile_read_failed` or `profile_write_failed` means the router could not read or save historical rates. Check access to the private state directory. Historical rates alone cannot start a forecast without new observations.

## Routing history

Open **Routing history** inside **Routing activity** for the latest events across all models. Each event names Claude or Codex; older saved events without a provider are Codex. The summary counts retained events, not requests. A switch compares two picks for the same model. **No pick** counts a scheduler call where the plugin did not choose an account; one request can cause several calls. A **Failover** is a successful CPA execution on another account after a failed execution for the same request trace. CPA execution events do not prove a reply reached the caller.

**Early refill detected** is separate from a scheduled window expiry and unused quota. Two fresh readings can confirm an early refill; a deadline change alone is not enough. For example, 94% used → 0% used can indicate a refill before the scheduled reset. The time is when the router observed it, not the provider’s refill time. Other members confirmed in the same window in the prior 10 minutes are context, not proof of a provider-wide refill. The detection only adds a history entry; it does not change routing.

**Window expired** shows the last quota sample before the router saw a used window expire. It does not measure wasted quota. For example, the router picks A, then B for the same model: that’s a switch. If CPA reports an error for A and a success for B on the same trace, that’s a failover. If the last five-hour sample showed 12% left, the history can show 12% even if more quota was used before reset.

**Account evidence** shows recorded reasons for individual accounts at a pick or no pick. Missing or incomplete evidence does not explain missing accounts. **Unknown** means there is not enough evidence to say; **Not offered by CPA** does not say why. **Pinned to another account** is shown only when established. For example, A may be usable while B was not offered.

**Sampled demand** counts picks, not no-pick events, across models in the 15 minutes before reset, excluding the reset instant. Eligible includes selected; partial evidence is marked. It cannot prove exact unused or wasted quota. For example, two picks may include one selection of A.

**Delivery** shows Combo’s separate observation: empty stream, failed before output, output forwarded, or interrupted. A selection reference links observations when available. It does not prove the client received output or that new usage occurred. For example, forwarded output may still be interrupted later.

History keeps up to 7 days and 65,536 events with private storage, or up to 4,096 events in memory only. **Load older events** retrieves up to 50 more events, newest first. The dialog reads the management-authenticated `GET /v0/management/plugins/quota-first-router/history` only when opened, paged or retried. It is not refreshed by dashboard polling. Closing the dialog clears its display and cancels an in-flight read. Active accounts use the monitor’s account labels; retired accounts use a short pseudonym.

## When quota comes back

A used-up Claude account stays skipped until its reset time, then is read again. The recovery steps below are for Codex.

The bars and the **Available** filter describe quota, not whether CLIProxyAPI (CPA) will route a request. When quota is exhausted, the warning icon and reset time replace routine routing and warmup waits. Weekly exhaustion waits for the weekly reset and a fresh check, even when the five-hour timer is idle. A failed quota read cannot confirm warmup; if the provider rejects the quota check with 401, sign in to the provider again. For example, a failed read leaves the last timer unconfirmed. Sign-in problems still appear. If quota is available but CPA still blocks the account, look for **Routing · On hold until**. A blank routing line does not guarantee service. A delay or cooldown alone does not mean a request failed.

When fresh readings show quota again, the router can check an old quota cooldown, even with warmup off. Recovery needs the matching CPA build, its numeric loopback address (`warmup_cpa_url`) and the management key in `cpa-management.key` inside the private `warmup_state_dir`. See [recovery setup](operations.md#automatic-quota-recovery). Recovery sends no test prompt and spends no reset credit. It does not change priority or bypass unrelated restrictions.

| Routing message | What it means |
| --- | --- |
| Checking recovery | The router is checking whether quota has returned. |
| Waiting for a normal request | CPA can try the account only if normal routing selects it. No extra request is sent. |
| Trying a normal request | That request is in progress. Check **Request Events** for the result. |
| On hold until … | CPA reports a wait until the time shown. The time is not a guarantee of service. |
| Checking with CPA | The hold has no current end time. |
| Sign-in required | Reconnect the account in CPA. The warning stays until CPA reports that sign-in is no longer needed, even if the current token still lets you read quota. After five consecutive Codex authorization failures (HTTP 401), if CPA also requires sign-in, the router checks that login hourly. A changed credential file or login ID triggers a new check on the next roster scan. |
| Unavailable in CPA | Check the account in CPA for other restrictions. |

For example, B has quota again at 10:00. If the next request goes to A, B waits. If B shows **On hold until 10:06**, check again then. No reset credit is needed.

## What warmup does

Warmup is for Codex only. For a Codex account, **Timer not started** means two fresh checks show no use and a five-hour reset that moves forward with the clock. A full bar alone is not enough. For example, at 9:00 the reset says 2:00 and at 9:01 it says 2:01. That suggests an idle timer. If it stays at 2:00, the timer is already running.

Optional warmup sends a small real request to start an idle timer. It uses quota, needs a matching CPA build and does not change routing order. It waits for usable quota, including weekly quota, and an idle account. A weekly reset alone does not trigger warmup. Warmup is not guaranteed to run. For example, an idle account with quota left that is busy with a request warms up only after it is quiet. Different members of one workspace warm up separately; unclear or duplicate logins are skipped. **Warmup waiting · quota unavailable** can refer to the warmup model. Next to an idle timer the row gives one short reason: **Warmup queued · starting soon**, **Warmup waiting · confirming the timer is idle**, or **Warmup already tried for this idle period**. When weekly or monthly quota is used up, the five-hour line reads **Timer not started · waits for weekly reset** (or monthly) and the single exhausted notice explains the rest. If warmup is off, the monitor cannot show that setting. The row does not repeat a quota warning or the same CPA cooldown.

When a quota wait ends, warmup checks the account and model again. For example, if the old wait ended at 10:00 and the timer is still idle, a normal request does not have to go first. A brief delay needs no action. After three failed checks in a row, **Warmup delayed · Check CPA access and account status** means to check the router’s connection to CPA and the account there. It retries automatically. A failed check does not send a warmup request.

If warmup starts first, a new unpinned request for that account can wait up to 3 seconds total, including retries. Other accounts and requests already running do not wait. Confirmation can take longer, but it does not hold the request.

After a warmup reply the router checks quota to confirm the timer. If the reply is uncertain, it can retry once, 10–20 minutes later, only if two new checks after the wait still show an idle timer and usable quota. A confirmed timer shows the usual countdown. **Warmup couldn’t confirm timer** does not mean routing failed.

## Codex reset credits

Only Codex accounts have reset credits. The reset icon under **Credits** on each eligible row shows the available count: **0** means none were reported as available; **?** means the count was not reported. Select the icon to check the latest credits for that login. The dialog lists every credit Codex reports, including used or expired ones, with its status and exact expiry when known. Available credits also show their time left. For example, if one expires in 3 days and another in 10, the first is marked **Used next**. There is one **Use 1 reset credit** button; it spends the eligible credit that expires first. Closing the dialog spends nothing.

The action is manual and separate from recovery. It does not send a warmup request, buy credits or change routing order. The plugin rechecks the credit before spending it. After Codex confirms a reset, the router checks that account right away. If it still looks exhausted, **Reset confirmed · Checking quota…** means the router can check up to four more times over the next minute. These checks spend no credits. You can close the dialog. The account stays under **Exhausted** until a reading shows quota again. A confirmed reset does not guarantee immediate routing. If Codex does not confirm the result, check quota and credits before trying again; the plugin does not retry the reset on its own.

## Refresh and history limits

The UI fetches cached diagnostics every five seconds while visible. **Refresh** reads the cache immediately. The embedded page follows the host’s theme; the standalone page follows the browser’s preference. Hidden tabs stop automatic reads and cancel an in-flight read; returning to the page refreshes it. The router's background quota checks continue even if the page is hidden or closed. Only one read is in flight; requests have a 10s timeout and bounded backoff up to 60s. Failures retain clearly labeled stale data except authentication rejection, which clears it. UI reads do not trigger provider quota GETs, inference, settings changes or scheduler picks. Claude accounts use their own 5-minute schedule described above. By default, each Codex account’s next check is due one minute after its last successful check finishes. A check finished at 10:00:04 is due at 10:01:04, without waiting for another 30-second account list check. Checks run one at a time, so a slow response can delay the next account. Resets can bring a check forward and errors can delay it. Default max age is 5m and timeout is 10s.

The cached **Routing activity** snapshot is separate from **Routing history**. It is memory-only: up to **200 decisions**, **200 coalesced incident records**, **100 candidate/exclusion details per decision**, **1,000 account rows**, bounded labels/model quota details and an **8 MiB API response**. Eviction/truncation counts are shown. If the cached view cannot fit within the response cap, the API returns 503 rather than an oversized response. Long labels are truncated; do not use the display as a unique identifier for colliding long names. Epoch/start time changes on restart/reconfiguration, clearing this snapshot’s activity. Where private storage is available, the router can retain hourly rate summaries separately. Neither view shows raw provider error bodies. Account labels may contain personal information, so access is management-only. All rendering uses text nodes, never account-provided HTML.

Enable Quota First Router in CPA under **Plugin management** to use the configured strategy; disable it to return to CPA routing and stop the worker. Disabled/unloaded plugins may lose both page and API registration. A 404 means unavailable, not confirmed disabled without host evidence. Use the host's Plugin management to check enablement/rollback. Resource CSP permits same-origin scripts/styles/connect/framing only; a new external dashboard origin is not automatically supported.

## Verification and release boundaries

Local candidate checks include Go race/unit/vet/format, offline packaging, Node controller race tests, actual CPA resource/menu/auth/routing integration, standalone and embedded Chrome checks and a five-minute concurrent monitor/routing history-rollover soak. See `docs/evidence/0.2.0/README.md` for measured results and honest pending gates.

Release packages must pass six matching native runs using the exact ZIPs. See [release status](release-status.md) for the result. The earlier v0.1.2 runs do not validate this version. Browser and warmup tests are tracked separately from the six-platform routing and monitor checks.
