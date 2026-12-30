'use strict';
(() => {
 const $ = id => document.getElementById(id);
 const endpoint = '/v0/management/plugins/quota-first-router/monitor';
 const historyEndpoint = '/v0/management/plugins/quota-first-router/history';
 const resetEndpoint = '/v0/management/plugins/quota-first-router/reset-credits';
 const priorityEndpoint = '/v0/management/plugins/quota-first-router/manual-priority';
 const hiddenAbort = Symbol('hidden tab');
 const pluginFrameSuffix = '/plugin-host/v0/resource/plugins/quota-first-router/monitor';
 let key = '', data = null, timer = null, controller = null, failures = 0, selectedModel = '', manualKey = false, allActivity = false, generation = 0;
 let resetAction = null;
 let priorityState = '';
 const hostedMonitor = location.pathname?.endsWith('/api/v1' + pluginFrameSuffix);
 const resetDialog = $('quota-reset');
 const historyDialog = $('routing-history');
 let historyView = null;
 let quotaFilter = 'all';
 const filterNames = {all:'All', available:'Available', exhausted:'Exhausted', 'five-exhausted':'5h exhausted', 'weekly-exhausted':'Weekly exhausted', free:'Free', attention:'Needs attention'};
 const activityLimit = 6;
 const systemTheme = matchMedia('(prefers-color-scheme: dark)');
 const reasons = {
  manual_priority:'Manual priority', manual:'Manual priority', smart_forecast:'Forecast favors this account',
  smart_outside:'Faster quota drop in a close call',
  smart_reset:'Reset fallback', smart_capacity:'Room for pending requests', smart_stable:'Kept the current account',
  smart_overload:'Preferred another account after a recent upstream error',
  smart_recovery:'Preferred another account after recent capacity pressure',
  ready:'Quota usable', exhausted:'Quota exhausted', stale:'Quota observation is stale', unknown:'Quota unknown',
  disabled:'Account disabled', free_plan_excluded:'Free plan excluded', identity_changed:'Credential changed; waiting for quota',
  reset_pending_refresh:'Reset passed; waiting for fresh quota', quota_unknown_delegate:'Quota unknown; delegated to CPA',
  no_usable_quota:'No observed usable quota', no_known_usable_quota:'No known usable quota',
  provider_not_exclusively_supported:'Not only Codex or only Claude; delegated to CPA',
  claude_weekly_reset:'Weekly quota resets first', claude_only:'Only usable account',
  claude_all_exhausted:'All Claude accounts look used up; CPA decided', caller_pin:'Pinned by the caller',
 };
 const providerNames = {claude:'Claude', codex:'Codex'};
 const providers = Object.keys(providerNames);
 // Stored history events without a provider are Codex.
 const providerOf = item => item?.decision?.reason === 'provider_not_exclusively_supported' ? null : !item?.provider || item.provider === 'codex' ? 'codex' : item.provider === 'claude' ? 'claude' : null;
 const reason = code => reasons[code] || (code ? 'Reason unknown' : 'Not offered / eligibility unknown');
 function node(tag, text, cls) {const n = document.createElement(tag);if(text!==undefined)n.textContent=String(text);if(cls)n.className=cls;return n;}
 function empty(el,text){el.replaceChildren(node('p',text,'muted'));}
 const stamp = value => value && !String(value).startsWith('0001') ? new Date(value).toLocaleString() : 'Not yet';
 function countdown(value, now) {
  const diff = timestamp(value) - now;
  if (!Number.isFinite(diff)) return 'Reset unknown';
  if (diff <= 0) return 'Waiting for reset check';
  const minutes = Math.ceil(diff / 60000);
  const hours = Math.floor(minutes / 60);
  if (!hours) return `${minutes}m`;
  if (hours < 24) return `${hours}h${minutes % 60 ? ` ${minutes % 60}m` : ''}`;
  return `${Math.floor(hours / 24)}d${hours % 24 ? ` ${hours % 24}h` : ''}`;
 }
 function timestamp(value) {
  return value && !String(value).startsWith('0001') ? Date.parse(value) : NaN;
 }
 function showTiming(next, reset) {
  let last = -Infinity, upcoming = Infinity;
  for (const a of next.accounts) {
   const read = timestamp(a.quota?.read_at), attempt = timestamp(a.next_refresh);
   if (Number.isFinite(read)) last = Math.max(last, read);
   if (Number.isFinite(attempt)) upcoming = Math.min(upcoming, attempt);
  }
  const elapsed = Number.isFinite(last) ? Math.max(0, Math.floor((Date.parse(next.server_time) - last) / 1000)) + 's ago' : 'Not yet';
  const attempt = Number.isFinite(upcoming) ? stamp(upcoming) : 'Not scheduled';
  const status = $('connection');
  status.className = 'good';
  status.hidden = false;
  status.textContent = (reset ? 'History reset · ' : '') + 'Last read: ' + elapsed;
  $('next-attempt').textContent = 'Next attempt: ' + attempt;
 }
 function inheritedKey(){try{let raw=localStorage.getItem('cli-proxy-auth');if(!raw)return '';if(raw.startsWith('enc::v2::')){const bytes=Uint8Array.from(atob(raw.slice(9)),c=>c.charCodeAt(0));const salt=new TextEncoder().encode('cli-proxy-api-webui::secure-storage|'+location.host);for(let i=0;i<bytes.length;i++)bytes[i]^=salt[i%salt.length];raw=new TextDecoder().decode(bytes);}const state=JSON.parse(raw).state;const base=new URL(state.apiBase||location.origin,location.origin);return base.origin===location.origin&&typeof state.managementKey==='string'?state.managementKey:'';}catch{return '';}}
 function setTheme() {
  let value;
  try {
   if (parent !== window) {
    const root = parent.document.documentElement;
    value = root.dataset.theme || root.dataset.themeMode;
   }
  } catch { /* A standalone page just uses the browser preference. */ }
  if (value !== 'light' && value !== 'dark') value = systemTheme.matches ? 'dark' : 'light';
  if (document.documentElement.dataset.theme !== value) document.documentElement.dataset.theme = value;
 }
 function disconnect(message) {
  const historyWasOpen = historyDialog.open;
  generation++; controller?.abort(); key=''; data=null; failures=0; selectedModel=''; manualKey=false; allActivity=false;
  priorityState = '';
  showPriorityMessage('');
  renderPriority();
  resetAction = null;
  if (resetDialog.open) resetDialog.close();
  closeHistory();
  $('reset-account').textContent = ''; $('reset-message').textContent = '';
  clearTimeout(timer);
  for (const id of ['private','toolbar','signout','health','routing-mode','model-filter','activity-more']) $(id).hidden = true;
  quotaFilter = 'all';
  for (const id of ['accounts','activity','health','routing-mode','coverage','history-note','next-attempt','activity-count','activity-picks','filter-status']) $(id).replaceChildren();
  updateFilterCounts({all:0, available:0, exhausted:0, 'five-exhausted':0, 'weekly-exhausted':0, free:0, attention:0});
  $('routing-activity').open = false;
  $('model').replaceChildren(node('option','Latest model'));
  $('model').firstChild.value=''; $('search').value=''; $('login').hidden=false;
  $('connection').textContent=message; $('connection').className=message ? 'warning' : ''; $('connection').hidden=!message;
  if (historyWasOpen) $('key').focus();
 }
 function schedule(){clearTimeout(timer);if(!document.hidden&&key)timer=setTimeout(load,Math.min(60000,5000*2**Math.min(failures,4)));}
 async function load(){if(controller||!key||document.hidden||priorityState==='saving')return;clearTimeout(timer);controller=new AbortController();const current=controller,epoch=generation,timeout=setTimeout(()=>current.abort(),10000);$('refresh').disabled=true;
  try {
   const response = await fetch(endpoint,{headers:{Authorization:'Bearer '+key},signal:current.signal,cache:'no-store',credentials:'same-origin',redirect:'error'});
   if (epoch!==generation || current.signal.aborted) return;
   if (response.status===401 || response.status===403) { disconnect('Management access was rejected. Connect again to continue.'); return; }
   if (!response.ok) throw new Error(response.status===404?'Monitor unavailable. The plugin may be disabled or unloaded; check Plugin management.':`Monitor request failed (HTTP ${response.status}).`);
   const next = await response.json();
   if (epoch!==generation || current.signal.aborted) return;
   if (!next.history) throw new Error('Monitor is stopped or unavailable. Check Plugin management.');
   const reset = data && data.history.epoch!==next.history.epoch;
   if (!priorityState) showPriorityMessage('');
   priorityState = '';
   data=next;failures=0;render();updateResetResult();showTiming(next,reset);$('private').hidden=false;$('toolbar').hidden=false;$('signout').hidden=!manualKey;$('login').hidden=true;
  }
  catch(error){if(controller!==current||epoch!==generation||document.hidden||current.signal.reason===hiddenAbort)return;failures++;$('connection').className='warning';$('connection').hidden=false;$('connection').textContent=(data?'Displayed data is stale. ':'')+(error.name==='AbortError'?'Monitor request timed out.':error.message)+' Use Refresh to retry.';}
  finally {
   clearTimeout(timeout);
   if (controller===current) {
    controller=null; $('refresh').disabled=false;
    if(current.signal.reason===hiddenAbort&&!document.hidden)load();else schedule();
   }
  }
 }
 const resetCount = n => `${n} reset ${n === 1 ? 'credit' : 'credits'} left`;
 function resetTimeLeft(remaining) {
  if (remaining <= 0) return 'No time left';
  const mins = Math.floor(remaining / 60000);
  const hours = Math.floor(mins / 60);
  const days = Math.floor(hours / 24);
  const unit = (n, name) => `${n} ${name}${n === 1 ? '' : 's'}`;
  let time = 'less than 1 minute';
  if (days) time = [unit(days, 'day'), hours % 24 && unit(hours % 24, 'hour')].filter(Boolean).join(' and ');
  else if (hours) time = unit(hours, 'hour');
  else if (mins) time = unit(mins, 'minute');
  return `${time} left`;
 }
 function renderResetCredits(credits) {
  const details = $('reset-credit-details'), list = $('reset-credit-list');
  list.replaceChildren();
  details.hidden = !Array.isArray(credits) || credits.length === 0;
  if (details.hidden) return;
  const now = Date.now();
  const statuses = new Map([['available','Available'], ['redeemed','Used'], ['expired','Expired'], ['redeeming','Being used']]);
  for (const credit of credits) {
   const row = node('li');
   const end = Date.parse(credit.expires_at);
   const past = Number.isFinite(end) && end <= now;
   const status = credit.status === 'available' && past ? 'Expired' : statuses.get(credit.status) || 'Status not reported';
   const heading = node('div', undefined, 'credit-heading');
   heading.append(node('strong', status));
   if (credit.use_next === true && !past) heading.append(node('span', 'Used next', 'badge'));
   row.append(heading);
   if (Number.isFinite(end)) {
    const time = node('time', new Date(end).toLocaleString());
    time.dateTime = credit.expires_at;
    const info = node('div', undefined, 'credit-expiry');
    info.append(node('span', past ? 'Expiry was ' : 'Expires '), time);
    if (credit.status === 'available' && !past) info.append(node('span', ' · ' + resetTimeLeft(end - now)));
    row.append(info);
   } else row.append(node('div', 'No expiry reported', 'credit-expiry'));
   list.append(row);
  }
 }
 const resetMessages = {
  reset: 'Reset confirmed · Checking quota…',
  already_redeemed: 'This credit was already used. Quota will refresh shortly.',
  nothing_to_reset: 'Codex says there are no limits to reset right now.',
  no_credit: 'That reset credit is no longer available.',
  no_eligible_credit: 'There is no usable reset credit right now.',
  account_changed: 'This login changed or could not be verified. Refresh and check again.',
  reset_in_progress: 'A reset is already running for this account.',
  check_again: 'This confirmation expired. Close this window and check again.',
  reset_credits_unavailable: 'Could not check reset credits. Close this window and try again.',
  outcome_unknown: 'Could not confirm the reset. Check your quota and credits before trying again.',
  try_later: 'Too many checks are open. Try again shortly.'
 };
 function actionHeaders(method) {
  const headers = {};
  if (!hostedMonitor || manualKey) headers[hostedMonitor ? 'X-Management-Key' : 'Authorization'] = hostedMonitor ? key : 'Bearer ' + key;
  if (method === 'POST') headers['Content-Type'] = 'application/json';
  return headers;
 }
 async function resetRequest(method, index, observed, ticket) {
  const headers = actionHeaders(method);
  const url = method === 'GET' ? `${resetEndpoint}?auth_index=${encodeURIComponent(index)}&observed_at=${observed}` : resetEndpoint;
  const r = await fetch(url, {method, headers, body: method === 'POST' ? JSON.stringify({ticket}) : undefined,
   signal: AbortSignal.timeout(12000), cache:'no-store', credentials:'same-origin', redirect:'error'});
  if (r.status === 401 || r.status === 403) return {code:'access_rejected'};
  return r.json();
 }
 function showResetResult(text, done = false) {
  $('reset-message').textContent = text;
  $('reset-confirm').hidden = true;
  $('reset-close').disabled = false;
  $('reset-close').textContent = done ? 'Close' : 'Cancel';
  if (done) $('reset-close').focus();
 }
 async function openReset(a) {
  if (resetDialog.open) return;
  const action = resetAction = {index:a.auth_index, id:a.id, epoch:data.history.epoch, ticket:null, pending:false};
  $('reset-account').textContent = accountTitle(a);
  showResetResult('Checking available resets…');
  renderResetCredits();
  resetDialog.showModal();
  try {
   const result = await resetRequest('GET', action.index, Date.parse(a.quota?.read_at));
   if (resetAction !== action || !resetDialog.open) return;
   if ((result.code === 'ready' || result.code === 'no_eligible_credit') && Number.isSafeInteger(result.available_count)) {
    renderResetCredits(result.credits);
    if (result.code === 'ready' && result.ticket) {
     action.ticket = result.ticket;
     $('reset-message').textContent = `${resetCount(result.available_count)}. Confirm to use one credit to reset this account’s Codex limits.`;
     $('reset-confirm').hidden = false;
     $('reset-confirm').disabled = false;
    } else showResetResult(`${resetCount(result.available_count)}. ${resetMessages.no_eligible_credit}`, true);
   } else showResetResult(result.code === 'access_rejected' ? 'Management access was rejected.' :
    resetMessages[result.code] || resetMessages.reset_credits_unavailable, true);
  } catch {
   if (resetAction === action && resetDialog.open) showResetResult(resetMessages.reset_credits_unavailable, true);
  }
 }
 async function confirmReset() {
  const action = resetAction;
  if (!action?.ticket || action.pending || !resetDialog.open) return;
  action.pending = true;
  $('reset-close').disabled = true; $('reset-confirm').disabled = true;
  $('reset-message').textContent = 'Asking Codex to reset the limits…';
  let result;
  try { result = await resetRequest('POST', action.index, null, action.ticket); }
  catch { result = {code:'outcome_unknown'}; }
  const code = result?.code;
  if (resetAction !== action || !resetDialog.open) return;
  action.pending = false;
  action.ticket = null;
  if (code === 'reset') action.confirmedAt = timestamp(result.confirmed_at);
  renderResetCredits(); // The pre-confirmation credit list is no longer current.
  showResetResult(code === 'access_rejected' ? 'Management access was rejected.' : resetMessages[code] || resetMessages.outcome_unknown, true);
  load();
 }
 // Use the normal monitor refresh, not a second poll or another credit request.
 function updateResetResult() {
  const action = resetAction;
  if (!action?.confirmedAt || !resetDialog.open || timestamp(data.server_time) < action.confirmedAt) return;
  const a = data.accounts.find(r => r.auth_index === action.index && r.id === action.id);
  if (a?.reset_checking && data.history.epoch === action.epoch) return;
  let message = 'Reset confirmed. Check the account row for the latest quota.';
  if (a && data.history.epoch === action.epoch && !a.last_error && timestamp(a.quota?.read_at) > action.confirmedAt) {
   if (a.availability === 'ready') message = 'Reset confirmed. Quota is available again.';
   if (a.availability === 'exhausted') message = 'Reset confirmed. Codex still reports exhausted quota. Regular checks will continue.';
  }
  $('reset-message').textContent = message;
  action.confirmedAt = null;
 }
 function quotaReading(q, now, title, stale, idle=false, idleWait='') {
  const reading = node('div', undefined, 'quota-reading');
  const meta = node('div', undefined, 'quota-meta');
  const name = node('span', title, 'quota-name');
  name.setAttribute('aria-hidden', 'true');
  meta.append(name);
  if (!Number.isFinite(q?.utilization)) {
   const missing = node('span', 'Not reported');
   missing.setAttribute('role', 'note');
   missing.setAttribute('aria-label', title + ' quota not reported');
   meta.append(missing);
   reading.append(meta);
   return reading;
  }
  const remaining = Math.min(100, Math.max(0, 100 - q.utilization));
  const display = remaining > 0 && remaining < .1 ? '<0.1' : Math.round(remaining * 10) / 10;
  const text = display + '%';
  const value = node('strong', text, 'quota-value');
  value.setAttribute('aria-hidden', 'true');
  if (remaining === 0 && !stale) reading.dataset.empty = 'true';
  const bar = node('progress', undefined, 'quota-bar');
  bar.max = 100;
  bar.value = remaining;
  bar.dataset.tone = stale ? 'cached' : remaining >= 70 ? 'good' : remaining >= 25 ? 'low' : 'critical';
  bar.setAttribute('aria-label', `${title} quota remaining`);
  bar.setAttribute('aria-valuetext', stale ? `${text} at last check (stale)` : text);
  const resetAt = timestamp(q.resets_at);
  const isIdle = idle && !stale;
  const timeLeft = isIdle ? 'Timer not started' + (idleWait ? ' · waits for ' + idleWait + ' reset' : '') : countdown(q.resets_at, now);
  const running = !isIdle && resetAt > now;
  const reset = node('span', running ? 'Resets in ' + timeLeft : timeLeft, 'quota-caption');
  if (!isIdle && Number.isFinite(resetAt)) reset.title = 'Reset: ' + stamp(q.resets_at);
  if (running) {
   reset.setAttribute('role', 'timer');
   reset.setAttribute('aria-label', title + ' resets in ' + timeLeft);
  }
  meta.append(reset);
  reading.append(bar, value, meta);
  return reading;
 }
 const displayEmail = email => email.replace(/@googlemail\.com$/i, '@gmail.com');
 const planNames = new Map([['free','Free'],['go','Go'],['plus','Plus'],['pro','Pro'],['max','Max'],['team','Team'],['business','Business'],['enterprise','Enterprise'],['edu','Edu']]);
 function accountTitle(a) {
  if (a.email) return displayEmail(a.email);
  // Older snapshots may only have the file name, including Codex's plan suffix.
  const id = a.id;
  const stem = id.replace(/\.json$/i, '');
  const codex = /^codex-(?:(?:9router-)?[0-9a-f]{8}-)?/i;
  const candidate = codex.test(stem) ? stem.replace(codex, '').replace(/-(?:free|plus|pro|team|business|enterprise|edu)$/i, '') : stem.replace(/^claude-/i, '');
  return /^[\w.!#$%&'*+\/=?^_`{|}~-]+@(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z0-9]+$/i.test(candidate) ? displayEmail(candidate) : id;
 }
 const modelKey = model => (model || '').trim().toLowerCase().replace(/^(?:codex|claude)\//, '');
 function quotaAvailability(a, model, now) {
  if (a.last_error) return 'stale';
  if (a.availability === 'exhausted' || a.availability === 'stale') return a.availability;
  const windows = a.quota?.model_windows?.[modelKey(model)] || [];
  const elapsed = w => w.resets_at && Date.parse(w.resets_at) <= now;
  if (windows.some(w => w.utilization >= 100 && !elapsed(w))) return 'exhausted';
  if (windows.some(elapsed)) return 'reset_pending_refresh';
  return a.availability;
 }
 function quotaGroup(a, model, now) {
  if (a.free_plan_excluded === true) return 'free';
  const status = quotaAvailability(a, model, now);
  return status === 'ready' ? 'available' : status === 'exhausted' ? 'exhausted' : '';
 }
 function exhaustedWindows(a, now) {
  if (a.free_plan_excluded === true || a.last_error || !['ready', 'exhausted'].includes(a.availability)) return [];
  const blocked = w => w && Number.isFinite(w.utilization) && w.utilization >= 100 &&
   (!w.resets_at || Date.parse(w.resets_at) > now);
  const matches = [];
  if (!a.quota?.five_hour_absent && blocked(a.quota?.five_hour)) matches.push('five-exhausted');
  if (!a.quota?.five_hour_absent && blocked(a.quota?.seven_day)) matches.push('weekly-exhausted');
  return matches;
 }
 // Current account problems only. Used-up quota, cooldowns and recovery waits
 // clear by themselves and are not problems to fix.
 function needsAttention(a) {
  return Boolean(a.last_error) || a.routing_status === 'sign_in' || a.routing_status === 'unavailable';
 }
 function updateFilterCounts(counts) {
  for (const [filter, title] of Object.entries(filterNames)) {
   const button = $('filter-' + filter);
   const label = title + ' (' + counts[filter] + ')';
   if (button.getAttribute('aria-label') !== label) {
    button.replaceChildren(node('span', title), node('span', counts[filter], 'filter-count'));
    button.setAttribute('aria-label', label);
   }
   button.setAttribute('aria-pressed', String(quotaFilter === filter));
  }
 }
 function orderedAccounts(accounts) {
  // Neither changing estimates nor recent picks should move a row under a pin.
  return accounts.map(account => ({account, title:accountTitle(account)}))
   .sort((a,b) => a.title.localeCompare(b.title) || a.account.id.localeCompare(b.account.id))
   .map(item => item.account);
 }
 function showPriorityMessage(text, error = false) {
  const message = $('priority-message');
  message.className = error ? 'warning' : 'muted';
  message.textContent = text;
 }
 function renderPriority() {
  for (const provider of providers) {
   const preference = data?.manual_priority?.[provider];
   const index = preference?.auth_index;
   const account = index && data.accounts.find(a => a.auth_index === index && providerOf(a) === provider);
   $('priority-notice-' + provider).hidden = !index;
   $('priority-name-' + provider).textContent = index ? (account ? accountTitle(account) : 'Account not listed') : '';
   const detail = $('priority-detail-' + provider);
   detail.textContent = '';
   if (!index) continue;
   const end = preference.until ? 'Until 5h quota ends at ' + stamp(preference.until) : 'Waiting for timer to start · Until 5h quota ends';
   detail.textContent = 'Router-wide · ' + (preference.paused ? 'Temporarily falling back · ' : '') + end;
   $('priority-clear-' + provider).setAttribute('aria-disabled', String(Boolean(priorityState)));
  }
 }
 const priorityErrors = new Map([
  ['stale_priority', 'Manual priority changed. Check the latest choice before trying again.'],
  ['not_eligible', 'Account or quota changed. Check the updated row before trying again.'],
  ['priority_unavailable', 'Manual priority is unavailable. Check the router’s private state directory.'],
  ['invalid_request', 'Could not change manual priority. Refresh and try again.'],
 ]);
 async function changePriority(provider, preference, account) {
  if (!key || !preference || preference !== data?.manual_priority?.[provider] || priorityState || (!account && !preference.auth_index)) return;
  const body = {provider, action: account ? 'set' : 'clear', revision: preference.revision};
  if (account) {
   body.auth_index = account.auth_index;
   body.priority_key = account.priority_key;
  }
  const epoch = generation;
  // An older poll must neither undo the change nor block the follow-up read.
  clearTimeout(timer);
  controller?.abort(); controller = null;
  priorityState = 'saving';
  $('refresh').disabled = true;
  for (const p of providers) $('priority-clear-' + p).setAttribute('aria-disabled', 'true');
  for (const pin of $('accounts').querySelectorAll('.priority-pin')) pin.setAttribute('aria-disabled', 'true');
  const name = providerNames[provider];
  showPriorityMessage(account ? `Setting ${name} manual priority…` : `Resuming automatic ${name} routing…`);
  let result, saved = false;
  try {
   const response = await fetch(priorityEndpoint, {method:'POST', headers:actionHeaders('POST'), body:JSON.stringify(body),
    signal:AbortSignal.timeout(10000), cache:'no-store', credentials:'same-origin', redirect:'error'});
   if (epoch !== generation) return;
   if (response.status === 401 || response.status === 403) {
    disconnect('Management access was rejected. Connect again to continue.');
    return;
   }
   result = await response.json();
   saved = response.ok && result?.ok === true;
  } catch { /* Never retry a write or display raw response details. */ }
  if (epoch !== generation) return;
  priorityState = 'refreshing';
  $('refresh').disabled = false;
  const success = account ? `${name} manual priority saved.` : `Automatic ${name} routing resumed.`;
  showPriorityMessage(saved ? success : priorityErrors.get(result?.code) || 'Could not confirm the change. Check the latest priority before trying again.', !saved);
  load();
 }
 function priorityPin(a, chosen) {
  const provider = providerOf(a);
  const preference = data.manual_priority?.[provider];
  if (!preference || !a.auth_index || (!chosen && !a.priority_key)) return null;
  const pin = node('button', undefined, 'priority-pin');
  pin.type = 'button';
  pin.dataset.priorityId = a.id;
  pin.setAttribute('aria-label', 'Manual priority for ' + providerNames[provider] + ' account ' + accountTitle(a) + ' router-wide until 5h quota ends');
  pin.setAttribute('aria-pressed', String(chosen));
  pin.setAttribute('aria-disabled', String(Boolean(priorityState)));
  pin.title = chosen ? 'Resume automatic routing' : 'Give manual priority router-wide until 5h quota ends';
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  path.setAttribute('d', 'M14 3 21 10 18 11 14 15 14 19 5 10 9 10 13 6 Z M9.5 14.5 3 21');
  svg.append(path); pin.append(svg);
  pin.addEventListener('click', event => {
   // A quick response can replace the button before a double-click finishes.
   if (event.detail > 1) return;
   changePriority(provider, preference, chosen ? null : a);
  });
  return pin;
 }
 function resetBadge(a, stale) {
  const count = a.quota?.reset_credits_available;
  const known = Number.isSafeInteger(count) && count >= 0;
  if (!a.can_check_resets && !known) return null;
  const action = known && count > 0 ? 'Reset limits' : 'Check resets';
  const summary = known ? `${resetCount(count)}${stale || a.last_error ? ' · last read' : ''}` : 'Reset credits not reported';
  const badge = node(a.can_check_resets ? 'button' : 'span', undefined, 'reset-badge');
  badge.title = a.can_check_resets ? `${action} · ${summary}` : summary;
  badge.setAttribute('aria-label', a.can_check_resets ? `${action} for ${accountTitle(a)} · ${summary}` : summary);
  badge.dataset.available = String(known && count > 0 && !stale && !a.last_error);
  if (a.can_check_resets) {
   badge.type = 'button'; badge.dataset.resetIndex = a.auth_index;
   badge.setAttribute('aria-haspopup', 'dialog');
   badge.addEventListener('click', () => openReset(a));
  }
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  path.setAttribute('d', 'M3 4v5h5 M3.8 9a8 8 0 1 1 .8 8');
  svg.append(path);
  const number = node('span', known ? count : '?');
  number.setAttribute('aria-hidden', 'true');
  badge.append(svg, number);
  return badge;
 }
 function cooldownTime(value, now) {
  const until = timestamp(value);
  if (!(until > now)) return '';
  const date = new Date(until);
  const day = date.toDateString() === new Date(now).toDateString() ? '' : date.toLocaleDateString([], {month:'short', day:'numeric'}) + ', ';
  return day + date.toLocaleTimeString([], {hour:'2-digit', minute:'2-digit'});
 }
 function routingNotice(a, now, exhausted) {
  switch (a.routing_status) {
   case 'cooldown': {
    if (exhausted) return '';
    const end = cooldownTime(a.routing_until, now);
    return end ? 'Routing · On hold until ' + end : 'Routing · Checking with CPA';
   }
   case 'checking': return 'Routing · Checking recovery';
   case 'trial_ready': return 'Routing · Waiting for a normal request';
   case 'trial_running': return 'Routing · Trying a normal request';
   case 'sign_in': return 'Sign-in required';
   case 'unavailable': return 'Routing · Unavailable in CPA';
   default: return '';
  }
 }
 const countsFormat = new Intl.NumberFormat();
 const rateFormat = new Intl.NumberFormat(undefined, {maximumSignificantDigits:3});
 const validCount = n => Number.isSafeInteger(n) && n >= 0;
 function forecastSummary(smart, now) {
  if (!smart) return '';
  const parts = [];
  switch (smart.status) {
   case 'learning': parts.push('Learning'); break;
   case 'quiet': parts.push('Quiet · No quota use observed'); break;
   case 'unavailable': parts.push('Estimate unavailable'); break;
   case 'observed': {
    parts.push('Observed');
    const windowName = smart.window === '5h' ? '5h' : smart.window === 'weekly' ? 'Weekly' : '';
    if (windowName && Number.isFinite(smart.rate) && smart.rate > 0) parts.push(windowName + ': ' + rateFormat.format(smart.rate) + ' pts/hour');
    const end = typeof smart.exhaustion_at === 'string' && cooldownTime(smart.exhaustion_at, now);
    if (end) parts.push('Est. empty at ' + end);
    if (['low','medium','high'].includes(smart.confidence)) parts.push(smart.confidence + ' confidence');
    break;
   }
   default: return '';
  }
  if (validCount(smart.reserved) && smart.reserved > 0) parts.push(countsFormat.format(smart.reserved) + ' reserved');
  return parts.join(' · ');
 }
 function quotaLeft(left) {
  if (!Number.isFinite(left) || left < 0 || left > 100) return '';
  return (left > 0 && left < .1 ? '<0.1' : Math.round(left * 10) / 10) + '% left';
 }
 function pickQuota(evidence) {
  return [['5h', evidence.five_left], ['Weekly', evidence.weekly_left]].flatMap(([label, left]) => {
   const amount = quotaLeft(left);
   return amount ? [`${label} ${amount}`] : [];
  });
 }
 // Use the pick's clock, never the latest check or today's quota bars.
 function pickFacts(evidence, at, claude, earliest) {
  const parts = pickQuota(evidence);
  if (claude) {
   // Claude is ordered by its weekly reset and has no estimates.
   if (timestamp(evidence.reset_at) > at) parts.push('Weekly reset in ' + countdown(evidence.reset_at, at));
   return parts.join(' · ');
  }
  for (const [label, value] of [['Reset', evidence.reset_at], ...(!earliest ? [['Est. empty', evidence.exhaustion_at]] : [])]) {
   const minutes = (timestamp(value) - at) / 60000;
   if (minutes > 0) parts.push(`${label} in ${minutes < 1 ? '<1' : Math.round(minutes)} min`);
  }
  if (!earliest && ['5h','weekly'].includes(evidence.window) && Number.isFinite(evidence.rate) && evidence.rate > 0) {
   parts.push((evidence.window === '5h' ? '5h' : 'Weekly') + ': ' + rateFormat.format(evidence.rate) + ' pts/hour');
   if (['medium','high'].includes(evidence.confidence)) parts.push(evidence.confidence + ' confidence');
  } else if (!earliest && !(timestamp(evidence.exhaustion_at) > at)) parts.push('No reliable estimate');
  if (evidence.tight === true) parts.push('Little room after pending work');
  return parts.join(' · ');
 }
 const pickReasons = new Map([
  ['manual','Manual priority'], ['pin','Pinned by the caller'], ['only','Only eligible account'],
  ['tie','Account ID broke the tie'], ['outside',reasons.smart_outside], ['stable',reasons.smart_stable],
  ['gain','Expected to fit more requests'], ['capacity',reasons.smart_capacity],
  ['overload',reasons.smart_overload], ['recovery',reasons.smart_recovery],
 ]);
 function pickComparison(record, labelFor) {
  if (!providerOf(record)) return null;
  const {auth_id, comparison, reason:code} = record.decision;
  if (!auth_id || !comparison?.selected) return null;
  const {selected, alternative, basis, horizon_minutes} = comparison;
  const at = timestamp(record.at);
  const claude = providerOf(record) === 'claude';
  const earliest = data.routing_mode === 'earliest_reset';
  const why = claude ? reason(code) : basis === 'deadline'
   ? (code === 'smart_forecast' ? 'Estimated to run out sooner' : 'Nearest known reset')
   : pickReasons.get(basis) || reason(code);
  const horizon = !earliest && Number.isInteger(horizon_minutes) && horizon_minutes >= 60 && horizon_minutes <= 120
   ? ` · ${horizon_minutes} min simulation` : '';
  const lines = [['Selected', pickFacts(selected, at, claude, earliest)]];
  if (alternative) {
   const name = alternative.auth_id && labelFor(alternative.auth_id);
   lines.push(['Alternative', [name, pickFacts(alternative, at, claude, earliest)].filter(Boolean).join(' · ')]);
  }
  const switchCause = !claude && record.switch_cause === 'capacity' ? 'Switched: more room for pending work' : '';
  return {heading:'At pick · ' + why + horizon, lines, switchCause};
 }
 function renderComparison(comparison) {
  const block = node('div', undefined, 'pick-comparison');
  if (comparison.switchCause) block.append(node('p', comparison.switchCause, 'pick-heading'));
  block.append(node('p', comparison.heading, 'pick-heading'));
  const list = node('dl');
  for (const [label, facts] of comparison.lines) list.append(node('dt', label), node('dd', facts));
  block.append(list);
  return block;
 }
 function renderAccount(a, record, now) {
  const account = node('article', undefined, 'account');
  account.dataset.accountId = a.id;
  const provider = providerOf(a), claude = provider === 'claude';
  account.dataset.provider = provider;
  const identity = node('header', undefined, 'account-head');
  const title = node('h3', accountTitle(a));
  account.setAttribute('aria-label', title.textContent);
  const availability = quotaAvailability(a, record?.model, now);
  const exhausted = availability === 'exhausted';
  const meta = [];
  const plan = planNames.get(a.quota?.plan_type);
  if (plan) meta.push(plan);
  if (!exhausted && availability !== 'ready' && availability !== 'unknown') meta.push(reason(availability));
  identity.append(title);
  const chosen = Boolean(a.auth_index && data.manual_priority?.[provider]?.auth_index === a.auth_index);
  const tags = node('div', undefined, 'account-tags');
  if (meta.length) tags.append(node('p', meta.join(' · '), 'account-meta'));
  if (record?.decision?.auth_id === a.id && a.free_plan_excluded !== true) {
   account.dataset.selected = 'true';
   tags.append(node('span', 'Selected', 'badge'));
   const switchedForRoom = provider === 'codex' && record.switch_cause === 'capacity';
   tags.append(node('p', switchedForRoom ? 'Switched: more room for pending work' : reason(record.decision.reason), 'account-meta'));
  }
  if (exhausted) {
   account.dataset.exhausted = 'true';
   const warning = node('span', '!', 'quota-alert');
   warning.title = 'Quota exhausted';
   warning.setAttribute('role', 'img');
   warning.setAttribute('aria-label', warning.title);
   tags.append(warning);
  }
  const stale = !a.quota || !!a.last_error || ['stale', 'reset_pending_refresh'].includes(a.availability);
  if (tags.children.length) identity.append(tags);
  account.append(identity);
  const monthly = a.quota?.five_hour_absent;
  const blocking = w => !stale && w.utilization >= 100 && (!w.resets_at || Date.parse(w.resets_at) > now);
  const longBlocked = Boolean(a.quota?.seven_day && blocking(a.quota.seven_day));
  if (!monthly) account.append(quotaReading(a.quota?.five_hour, now, '5 hours', stale, a.five_hour_idle === true, longBlocked && !claude ? 'weekly' : ''));
  else account.dataset.monthly = 'true';
  account.append(quotaReading(a.quota?.seven_day, now, monthly ? 'Monthly allowance' : 'Weekly', stale));
  const resets = claude ? null : resetBadge(a, stale || a.reset_checking);
  if (resets) account.append(resets);
  const pin = priorityPin(a, chosen);
  if (pin) account.append(pin);
  const model = modelKey(record?.model);
  if (model && (a.quota?.model_windows?.[model] || []).some(blocking)) account.append(node('p', record.model + ' quota limit reached', 'account-notice warning'));
  if (a.reset_checking) account.append(node('p', resetMessages.reset, 'account-notice'));
  if (a.last_error) account.append(node('p', a.last_error === 'quota_http_401' ? 'Quota check failed · Sign in to the provider again' : 'Quota check failed: ' + a.last_error, 'account-notice bad'));
  if (longBlocked) {
   account.append(node('p', (monthly ? 'Monthly' : 'Weekly') + ' quota exhausted · waiting for ' + (monthly ? 'monthly' : 'weekly') + ' reset and a fresh quota check', 'account-notice warning'));
  }
  // Recovery, warmup and reset credits are Codex-only.
  if (claude) return account;
  // Free accounts are still polled, but neither routing nor warmup uses them.
  // Only an account problem is worth showing on their rows.
  if (a.free_plan_excluded === true && !needsAttention(a)) return account;
  const route = a.free_plan_excluded === true && !['sign_in', 'unavailable'].includes(a.routing_status) ? '' : routingNotice(a, now, exhausted);
  if (route) {
   const notice = node('p', route, 'account-notice routing-notice');
   if (a.routing_status === 'sign_in' || a.routing_status === 'unavailable') notice.className += ' warning';
   account.append(notice);
  }
  if (a.free_plan_excluded === true) return account;
  // Keep separate warmup evidence, not a second copy of the same CPA wait.
  const check = route ? '' : 'Warmup waiting · account check';
  const end = a.warmup_status === 'account_cooldown' && cooldownTime(a.warmup_cooldown_until, now);
  const sameCooldown = a.routing_status === 'cooldown' && timestamp(a.routing_until) === timestamp(a.warmup_cooldown_until);
  const idleReason = a.five_hour_idle && !stale && !exhausted ? {
   pending: 'Warmup queued · starting soon',
   awaiting_idle: 'Warmup waiting · confirming the timer is idle',
   already_attempted: 'Warmup already tried for this idle period',
   quota_blocked: 'Warmup waiting · quota unavailable',
   traffic_in_flight: 'Warmup waiting · this account is busy',
   warmup_paused: 'Automatic warmup is paused',
   warmup_skipped: 'Warmup skipped · account or traffic changed', credential_unavailable: route ? '' : 'Warmup skipped · account unavailable',
   account_cooldown: end && !sameCooldown ? 'Warmup waiting · account cooldown until ' + end : check,
   model_unavailable: 'Warmup skipped · model unavailable', cpa_unavailable: route ? '' : 'Warmup delayed · Check CPA access and account status'
  }[a.warmup_status] : '';
  const timerActive = !stale && !a.five_hour_idle && Date.parse(a.quota?.five_hour?.resets_at) > now;
  const warmupNotice = (!stale ? {
   sent: 'Warmup sent · checking timer', checking: 'Warmup checking · waiting for timer',
   window_active: timerActive ? 'Timer running · warmup not confirmed' : '',
   refused: 'Warmup couldn’t start timer · request refused', not_confirmed: 'Warmup couldn’t confirm timer'
  }[a.warmup_status] : '') || (!stale && a.warmup_status === 'identity_unclear' ? 'Warmup skipped · account identity unclear' : '') || idleReason;
  if (warmupNotice) account.append(node('p', warmupNotice, a.warmup_status === 'refused' ? 'account-notice warning' : 'account-notice muted'));
  return account;
 }
 function render() {
  if (!data) return;
  const focusedPin = document.activeElement?.dataset?.priorityId;
  const focusedReset = document.activeElement?.dataset?.resetIndex;
  const focusedClear = providers.find(p => document.activeElement === $('priority-clear-' + p));
  renderPriority();
  const now = Date.parse(data.server_time), h = data.history;
  const availableModels = [...new Set(h.decisions.map(r => r.model).filter(Boolean))];
  const select = $('model');
  $('model-filter').hidden = availableModels.length < 2;
  if (availableModels.length < 2 || !availableModels.includes(selectedModel)) selectedModel = '';
  select.replaceChildren(node('option', 'Latest model'));
  select.firstChild.value = '';
  for (const model of availableModels) {
   const option = node('option', model);
   option.value = model;
   select.append(option);
  }
  select.value = selectedModel;
  // A chosen model only changes its own provider's pick; the other group keeps its latest.
  const records = {};
  for (const p of providers) {
   const own = h.decisions.filter(r => providerOf(r) === p);
   records[p] = own.find(r => r.model === selectedModel) || own[0];
  }
  const truncated = providers.reduce((sum, p) => sum + (records[p]?.truncated || 0), 0);
  const mode = $('routing-mode');
  mode.textContent = ({smart:'Smart Routing', earliest_reset:'Earliest Reset'})[data.routing_mode] || '';
  mode.hidden = !mode.textContent;
  const health = $('health');
  health.textContent = data.list_error ? 'Account list unavailable' : ({
   healthy: `${data.fresh_accounts}/${data.total_accounts} fresh`,
   starting: 'Checking quota…', no_accounts: '', degraded: 'Needs attention', failed: 'Quota checks failed',
  }[data.state] || '');
  if (data.warmup_error) health.textContent = [health.textContent, 'Warmup paused'].filter(Boolean).join(' · ');
  health.className = data.state === 'failed' ? 'bad' : data.state === 'healthy' && !data.warmup_error ? 'good' : 'warning';
  health.hidden = !health.textContent;
  $('coverage').hidden = !(data.accounts_truncated || truncated);
  $('coverage').textContent = `${data.accounts_truncated||0} accounts and ${truncated} candidate details omitted by safety limits.`;
  const search = $('search').value.trim().toLowerCase();
  const counts = {all:0, available:0, exhausted:0, 'five-exhausted':0, 'weekly-exhausted':0, free:0, attention:0};
  const list = $('accounts');
  $('long-window').textContent = data.accounts.some(a => a.quota?.five_hour_absent) ? 'Week / month' : 'Weekly left';
  $('credits-head').textContent = data.accounts.some(a => providerOf(a) === 'codex') ? 'Credits' : '';
  const rows = {claude:[], codex:[]};
  for (const a of orderedAccounts(data.accounts)) {
   if (!a.id.toLowerCase().includes(search) && !a.email?.toLowerCase().includes(search) && !accountTitle(a).toLowerCase().includes(search)) continue;
   const provider = providerOf(a), record = records[provider];
   if (!provider) continue;
   const group = quotaGroup(a, record?.model, now);
   counts.all++;
   if (group) counts[group]++;
   const windows = exhaustedWindows(a, now);
   for (const window of windows) counts[window]++;
   const attention = needsAttention(a);
   if (attention) counts.attention++;
   if (quotaFilter === 'all' || quotaFilter === group || windows.includes(quotaFilter) || quotaFilter === 'attention' && attention) rows[provider]?.push(renderAccount(a, record, now));
  }
  const shown = rows.claude.length + rows.codex.length;
  updateFilterCounts(counts);
  const filterStatus = shown + (shown === 1 ? ' account shown' : ' accounts shown');
  if ($('filter-status').textContent !== filterStatus) $('filter-status').textContent = filterStatus;
  list.replaceChildren(...providers.filter(p => rows[p].length).map(p => {
   const section = node('section', undefined, 'account-group');
   section.dataset.provider = p;
   const heading = node('h2', providerNames[p], 'group-head');
   heading.id = 'group-' + p;
   section.setAttribute('aria-labelledby', heading.id);
   section.append(heading, ...rows[p]);
   return section;
  }));
  if (focusedPin) {
   const pin = [...list.querySelectorAll('.priority-pin')].find(button => button.dataset.priorityId === focusedPin);
   (pin || $('filter-' + quotaFilter)).focus({preventScroll:true});
  } else if (focusedReset) {
   const reset = [...list.querySelectorAll('.reset-badge')].find(button => button.dataset.resetIndex === focusedReset);
   (reset || $('filter-' + quotaFilter)).focus({preventScroll:true});
  } else if (focusedClear && $('priority-notice-' + focusedClear).hidden) $('filter-' + quotaFilter).focus();
  if (!shown) empty(list, search ? 'No accounts match this search and filter.' : {
   all:'No accounts discovered.', available:'No accounts with usable quota.',
   exhausted:'No accounts with confirmed quota exhaustion.', 'five-exhausted':'No accounts with confirmed 5h exhaustion.',
   'weekly-exhausted':'No accounts with confirmed weekly exhaustion.', free:'No confirmed Free accounts.',
   attention:'No accounts need attention.',
  }[quotaFilter]);
  renderActivity();
 }
 function renderActivity() {
  if (!data) return;
  const h = data.history;
  const summaries = providers.map(provider => {
   const picks = h.decisions.filter(r => r.provider === provider && r.model && r.decision?.auth_id);
   let same = 0, changed = 0, previous = null;
   const byModel = new Map();
   for (const record of [...picks].reverse()) {
    const account = record.decision.auth_id, model = record.model;
    if (model && byModel.has(model) && byModel.get(model) !== account) same++;
    if (model) byModel.set(model, account);
    if (previous?.model && model && previous.model !== model && previous.account !== account) changed++;
    previous = {model, account};
   }
   return node('p', `${providerNames[provider]} · ${picks.length} ${picks.length === 1 ? 'pick' : 'picks'} · ${same} same-model ${same === 1 ? 'switch' : 'switches'} · ${changed} account and model ${changed === 1 ? 'change' : 'changes'}`);
  });
  const now = timestamp(data.server_time) || Date.now();
  const estimates = (data.routing_mode === 'earliest_reset' ? [] : data.accounts).filter(a => providerOf(a) === 'codex' && !a.free_plan_excluded).flatMap(a => {
   const summary = forecastSummary(a.smart, now);
   return summary ? [node('p', `Estimate · ${accountTitle(a)} · ${summary}`, 'forecast')] : [];
  });
  const previous = $('activity-picks').querySelector('details');
  const restoreFocus = previous && previous.querySelector('summary') === document.activeElement;
  const estimateDetails = node('details');
  estimateDetails.open = previous?.open || false;
  const toggle = node('summary', 'Codex estimates');
  estimateDetails.append(toggle, ...estimates);
  $('activity-picks').replaceChildren(node('strong', 'Recent picks · latest 200 decisions'), ...summaries, ...(estimates.length ? [estimateDetails] : []));
  if (restoreFocus) (estimates.length ? toggle : $('routing-activity').querySelector('summary')).focus({preventScroll:true});
  const accounts = new Map(data.accounts.map(a => [a.id, a]));
  const labelFor = id => id ? accountTitle(accounts.get(id) || {id}) : '';
  const events = h.decisions.filter(r => !selectedModel || r.model === selectedModel).map(r => {
   const comparison = pickComparison(r, labelFor);
   const accountId = r.decision.auth_id;
   const provider = providerNames[providerOf(r)] || 'Mixed or unsupported providers';
   return {
    kind: accountId ? 'selected' : 'delegated',
    title: accountId ? `Selected ${labelFor(accountId)}` : r.decision.reason === 'no_usable_quota' ? 'No pick' : 'CPA decided',
    detail: [provider, r.model, comparison ? '' : reason(r.decision.reason)].filter(Boolean).join(' · '),
    comparison, alternativeId: r.decision.comparison?.alternative?.auth_id,
    time: r.at, sequence: r.sequence, accountId, count: 1,
   };
  });
  for (const i of h.incidents) {
   const recovered = i.code === 'recovered';
   const name = labelFor(i.account);
   const subject = {quota:'Quota check', roster:'Account list', smart:'Smart Routing profile'}[i.kind] || 'Quota worker';
   events.push({
    kind: recovered ? 'recovered' : 'issue',
    title: `${subject} ${recovered ? 'recovered' : 'failed'}`,
    detail: [providerNames[providerOf(i)] || 'Mixed or unsupported providers', name, i.count > 1 ? `×${i.count}` : '', recovered ? '' : i.code].filter(Boolean).join(' · '),
    time: i.last_at || i.at, sequence: i.sequence,
   });
  }
  events.sort((a,b) => Date.parse(b.time) - Date.parse(a.time) || b.sequence - a.sequence);
  const items = [];
  for (const event of events) {
   const last = items.at(-1);
   if (event.count && last?.kind === event.kind && last.accountId === event.accountId && last.detail === event.detail &&
       last.alternativeId === event.alternativeId && JSON.stringify(last.comparison) === JSON.stringify(event.comparison)) last.count++;
   else items.push(event);
  }
  const issues = h.incidents.filter(i => i.code !== 'recovered').length;
  $('activity-count').textContent = issues ? `· ${issues} ${issues === 1 ? 'failure' : 'failures'} in history` : '';
  $('activity-empty').hidden = items.length > 0;
  $('activity').replaceChildren(...items.slice(0, allActivity ? items.length : activityLimit).map(item => {
   const row = node('li', undefined, 'activity-row');
   row.dataset.kind = item.kind;
   const dot = node('span', undefined, 'activity-dot');
   dot.setAttribute('aria-hidden', 'true');
   const label = node('div', undefined, 'activity-label');
   label.append(node('strong', item.title));
   if (item.count > 1) label.append(node('span', ` ×${item.count}`, 'detail'));
   if (item.detail) label.append(item.comparison ? node('span', ' · ' + item.detail, 'detail') : node('p', item.detail, 'detail'));
   const date = new Date(item.time);
   const time = node('time', Number.isFinite(date.getTime()) ? date.toLocaleTimeString([], {hour:'2-digit', minute:'2-digit'}) : '—');
   time.dateTime = item.time || '';
   time.title = stamp(item.time);
   row.append(dot, label, time);
   if (item.comparison) row.append(renderComparison(item.comparison));
   return row;
  }));
  const more = $('activity-more');
  more.hidden = items.length <= activityLimit;
  more.textContent = allActivity ? 'Show less' : 'Show more';
  more.setAttribute('aria-expanded', String(allActivity));
  const older = (h.decision_evictions || 0) + (h.incident_evictions || 0);
  $('history-note').textContent = older ? `${older} older events removed` : '';
  $('history-note').hidden = !older;
 }
 const switchCauses = new Map([
  ['not_offered','Not offered by CPA'], ['exhausted','Quota exhausted'], ['capacity','Less room for pending requests'],
  ['overload','Recent upstream error for this model'], ['unknown','Quota or eligibility unknown'],
  ['free_plan_excluded','Free plan excluded'],
 ]);
 const candidateReasons = new Map([
  ['ready','Quota usable'], ['exhausted','Quota exhausted'], ['free_plan_excluded','Free plan excluded'],
  ['disabled','Account disabled'], ['identity_changed','Credential changed'], ['not_offered','Not offered by CPA'],
  ['pinned_elsewhere','Pinned to another account'], ['unknown','Quota or eligibility unknown'],
  ['stale','Quota observation is stale'], ['reset_pending_refresh','Reset passed; waiting for fresh quota'],
 ]);
 const deliveryOutcomes = new Map([
  ['empty_stream','Empty stream'], ['failed_before_output','Failed before output'],
  ['forwarded','Output forwarded'], ['interrupted','Stream interrupted'],
 ]);
 const historyReason = (code, fallback) => code === 'deadline' ? 'Earlier reset or estimated limit' :
  pickReasons.get(code) || (Object.hasOwn(reasons, code) ? reasons[code] : fallback);
 function historyRow(e, labelFor) {
  const account = labelFor(e.account), details = [providerNames[providerOf(e)] || 'Mixed or unsupported providers'];
  if (e.model) details.push(e.model);
  let title;
  switch (e.kind) {
  case 'pick':
   title = e.from ? `Switched from ${labelFor(e.from)} to ${account}` : `Picked ${account}`;
   if (e.from && e.cause) details.push('Switch cause: ' + (switchCauses.get(e.cause) || historyReason(e.cause, 'Unknown')));
   if (e.reason) details.push(historyReason(e.reason, 'Pick reason not available'));
   details.push(...pickQuota(e));
   if (validCount(e.pending)) details.push(`${countsFormat.format(e.pending)} pending at pick`);
   if (validCount(e.eligible)) details.push(`${countsFormat.format(e.eligible)} eligible`);
   break;
  case 'no_pick':
   title = 'No pick';
   if (e.reason) details.push(historyReason(e.reason, 'Reason not available'));
   break;
  case 'execution':
   title = e.failed ? `Execution failed on ${account}` : e.failover ? `Failover to ${account}` : `Execution succeeded on ${account}`;
   if (e.failover) details.push(`After a failed execution on ${e.from ? labelFor(e.from) : 'another account'} for the same request trace`);
   if (Number.isInteger(e.status) && e.status >= 400 && e.status <= 599) details.push(`HTTP ${e.status}`);
   break;
  case 'delivery':
   title = `Delivery · ${account}`;
   details.push(deliveryOutcomes.get(e.outcome) || 'Outcome unavailable');
   if (typeof e.selection_ref === 'string' && e.selection_ref) details.push(`Selection reference: ${e.selection_ref}`);
   details.push('Combo observation, not proof the client received output or of new usage');
   break;
  case 'early_refill': {
   const windowName = e.window === 'five_hour' ? '5h' : e.window === 'weekly' ? 'Weekly' : 'Unknown window';
   title = `Early refill detected · ${account}`;
   details.push(windowName);
   const used = value => Number.isFinite(value) && value >= 0 && value <= 100 ? `${rateFormat.format(value)}% used` : 'use not reported';
   details.push(`${used(e.before_used)} → ${used(e.after_used)}`);
   if (validCount(e.related_members) && e.related_members > 0) details.push(`${countsFormat.format(e.related_members)} other ${e.related_members === 1 ? 'member' : 'members'} confirmed in the same window in the prior 10 minutes; not proof of a provider-wide refill`);
   details.push('Time shown is when the router observed it, not when the provider refilled');
   break;
  }
  case 'reset': {
   const windowName = e.window === '5h' ? '5h window' : e.window === 'weekly' ? 'Weekly window' : 'Window';
   title = `${windowName} expired · ${account}`;
   const sampleAt = Number.isFinite(timestamp(e.sampled_at)) ? ` at ${stamp(e.sampled_at)}` : '';
   details.push(`Last sample: ${quotaLeft(e.left) || 'quota not reported'}${sampleAt}`);
   if (Number.isFinite(timestamp(e.reset_at))) details.push(`Reset at ${stamp(e.reset_at)}`);
   break;
  }
  default: return null;
  }
  const row = node('li');
  row.tabIndex = -1;
  const heading = node('div', undefined, 'history-event-head');
  heading.append(node('strong', title));
  if (Number.isFinite(timestamp(e.at))) {
   const time = node('time', stamp(e.at), 'muted');
   time.dateTime = e.at;
   heading.append(time);
  }
  row.append(heading);
  row.append(node('p', details.join(' · '), 'muted'));
  if (e.kind === 'pick' || e.kind === 'no_pick') {
   const evidence = Array.isArray(e.candidates) ? e.candidates.filter(c => c && typeof c.account === 'string' && c.account)
    .map(c => `${labelFor(c.account)}: ${candidateReasons.get(c.reason) || 'Reason unknown'}`) : [];
   if (evidence.length) row.append(node('p', 'Account evidence: ' + evidence.join(' · '), 'history-evidence'));
   else row.append(node('p', 'Account evidence not recorded; this does not show why an account was or was not offered.', 'history-evidence'));
   if (e.candidates_truncated) row.append(node('p', 'Account evidence is incomplete; missing accounts cannot be explained.', 'history-evidence'));
  }
  if (e.kind === 'reset' && e.demand && typeof e.demand === 'object') {
   const fields = [['picks','picks'],['selected','selected'],['eligible','eligible (includes selected)'],
    ['excluded','excluded'],['not_offered','not offered'],['unknown','unknown']];
   const demand = fields.flatMap(([field, label]) => validCount(e.demand[field]) ? [`${countsFormat.format(e.demand[field])} ${label}`] : []);
   if (demand.length) row.append(node('p', `Sampled demand in 15 minutes before reset, across models: ${demand.join(' · ')}${e.demand.partial ? ' · Partial evidence' : ''}`, 'history-evidence'));
   else if (e.demand.partial) row.append(node('p', 'Sampled demand before reset: partial evidence.', 'history-evidence'));
  }
  return row;
 }
 function showHistoryPage(view, page, before) {
  if (!page?.summary || !Array.isArray(page.events)) throw new Error('Invalid history page');
  const accountLabels = new Map(data.accounts.map(a => [a.id, accountTitle(a)]));
  const labelFor = ref => accountLabels.get(page.accounts?.[ref]) || (ref ? 'Account ' + String(ref).slice(0, 8) : 'Unknown account');
  const rows = [];
  for (const e of page.events) {
   if (!Number.isSafeInteger(e?.sequence) || e.sequence <= 0 || view.seen.has(e.sequence) || (before && e.sequence >= before)) continue;
   const row = historyRow(e, labelFor);
   if (!row) continue;
   view.seen.add(e.sequence);
   rows.push(row);
  }
  $('history-events').append(...rows);
  const totals = [['picks','pick','picks'], ['switches','same-model switch','same-model switches'], ['no_picks','no pick','no picks'],
   ['failovers','failover','failovers'], ['failures','execution failure','execution failures'], ['resets','window expiry','window expiries'],
   ['early_refills','early refill','early refills']];
  $('history-summary').textContent = totals.flatMap(([field, singular, plural]) => {
   const n = page.summary[field];
   return validCount(n) ? [`${countsFormat.format(n)} ${n === 1 ? singular : plural}`] : [];
  }).join(' · ');
  const retention = [page.persistent ? 'Saved history · Up to 7 days' : 'In-memory history · Clears on restart'];
  if (Number.isFinite(timestamp(page.oldest_at))) retention.push(`Oldest event: ${stamp(page.oldest_at)}`);
  if (page.storage_error) retention.push('Could not save history. Check access to the private state directory.');
  if (validCount(page.dropped) && page.dropped > 0) retention.push(`${countsFormat.format(page.dropped)} ${page.dropped === 1 ? 'event' : 'events'} dropped`);
  $('history-retention').textContent = retention.join(' · ');
  view.before = Number.isSafeInteger(page.next_before) && page.next_before > 0 && (!before || page.next_before < before) ? page.next_before : null;
  $('history-status').textContent = !view.seen.size ? 'No routing events recorded.' : before && rows.length ? `${rows.length} older events loaded.` :
   view.before ? '' : 'No more events.';
  return rows[0];
 }
 async function loadHistory() {
  const view = historyView;
  if (!view || !historyDialog.open || !key || view.controller || view.done) return;
  const current = view.controller = new AbortController(), before = view.before, epoch = generation;
  const timeout = setTimeout(() => current.abort(), 10000);
  const active = () => historyView === view && historyDialog.open && generation === epoch;
  const next = $('history-next'), status = $('history-status');
  next.setAttribute('aria-disabled','true');
  status.className = 'muted small';
  status.textContent = before ? 'Loading older events…' : 'Loading routing history…';
  let error = '', first;
  try {
   const url = historyEndpoint + (before ? `?before=${before}` : '');
   const response = await fetch(url,{headers:{Authorization:'Bearer '+key},signal:current.signal,cache:'no-store',credentials:'same-origin',redirect:'error'});
   if (!active()) return;
   current.signal.throwIfAborted();
   if (response.status === 401 || response.status === 403) {
    disconnect('Management access was rejected. Connect again to continue.');
    return;
   }
   if (!response.ok) {
    error = response.status === 404 ? 'Routing history is unavailable. Check Plugin management.' : `Could not load routing history (HTTP ${response.status}).`;
    return;
   }
   const page = await response.json();
   if (!active()) return;
   current.signal.throwIfAborted();
   first = showHistoryPage(view, page, before);
   view.done = !view.before;
  } catch {
   error = current.signal.aborted ? 'Routing history request timed out.' : 'Could not load routing history.';
  } finally {
   clearTimeout(timeout);
   if (active()) {
    view.controller = null;
    next.setAttribute('aria-disabled','false');
    next.textContent = error ? 'Try again' : 'Load older events';
    if (error) { status.className = 'warning small'; status.textContent = error; }
    if (!error && document.activeElement === next) (first || status).focus();
    next.hidden = view.done;
   }
  }
 }
 function closeHistory() {
  historyView?.controller?.abort();
  historyView = null;
  if (historyDialog.open) historyDialog.close();
  for (const id of ['history-summary','history-retention','history-events','history-status']) $(id).replaceChildren();
  $('history-next').hidden = true;
 }
 $('open-history').addEventListener('click', () => {
  if (!data || !key || historyDialog.open) return;
  closeHistory();
  historyView = {seen:new Set(), before:null, controller:null, done:false};
  $('history-next').textContent = 'Load older events';
  historyDialog.showModal();
  $('history-content').scrollTop = 0;
  loadHistory();
 });
 $('history-next').addEventListener('click', loadHistory);
 $('close-history').addEventListener('click', closeHistory);
 historyDialog.addEventListener('cancel', event => { event.preventDefault(); closeHistory(); });
 historyDialog.addEventListener('close', () => {
  if (historyDialog.open) return;
  closeHistory();
  if (data && key) $('open-history').focus();
 });
 $('login').addEventListener('submit',event=>{event.preventDefault();generation++;key=$('key').value.trim();manualKey=Boolean(key);$('key').value='';failures=0;load();});
 const help = $('monitor-help');
 $('open-help').addEventListener('click',()=>{
  if (help.open) return;
  help.showModal();
  $('help-content').scrollTop = 0;
 });
 help.addEventListener('close',()=>$('open-help').focus());
 for (const p of providers) $('priority-clear-' + p).addEventListener('click', () => changePriority(p, data?.manual_priority?.[p]));
 $('reset-confirm').addEventListener('click', confirmReset);
 $('reset-close').addEventListener('click', () => { if (!resetAction?.pending) resetDialog.close(); });
 resetDialog.addEventListener('cancel', event => { if (resetAction?.pending) event.preventDefault(); });
 resetDialog.addEventListener('close', () => {
  const index = resetAction?.index;
  resetAction = null;
  const button = [...$('accounts').querySelectorAll('button')].find(b => b.dataset.resetIndex === index);
  (button || $('refresh')).focus();
 });
 $('refresh').addEventListener('click',load);
 $('signout').addEventListener('click',()=>{controller?.abort();disconnect('Key forgotten for this page. Connect again to continue.');$('key').focus();});
 $('search').addEventListener('input',render);$('model').addEventListener('change',()=>{selectedModel=$('model').value;render();});
 for (const filter of Object.keys(filterNames)) $('filter-' + filter).addEventListener('click',()=>{
  if (quotaFilter !== filter) { quotaFilter = filter; render(); }
 });
 $('activity-more').addEventListener('click',()=>{allActivity=!allActivity;renderActivity();});
 systemTheme.addEventListener('change',setTheme);
 document.addEventListener('visibilitychange',()=>{clearTimeout(timer);if(document.hidden)controller?.abort(hiddenAbort);else load();});
 try{if(parent!==window)new MutationObserver(setTheme).observe(parent.document.documentElement,{attributes:true,attributeFilter:['data-theme','data-theme-mode']});}catch{}
 setTheme();key=inheritedKey();if(key)load();else disconnect('');
})();
