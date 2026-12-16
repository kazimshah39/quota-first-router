'use strict';
(() => {
 const $ = id => document.getElementById(id);
 const endpoint = '/v0/management/plugins/quota-first-router/monitor';
 const resetEndpoint = '/v0/management/plugins/quota-first-router/reset-credits';
 const priorityEndpoint = '/v0/management/plugins/quota-first-router/manual-priority';
 const hiddenAbort = Symbol('hidden tab');
 const pluginFrameSuffix = '/plugin-host/v0/resource/plugins/quota-first-router/monitor';
 const consolePath = location.pathname?.endsWith('/api/v1' + pluginFrameSuffix)
  ? location.pathname.slice(0, -pluginFrameSuffix.length) : '';
 let key = '', data = null, timer = null, controller = null, failures = 0, selectedModel = '', manualKey = false, allActivity = false, generation = 0;
 let routing = null, routingReadAt = null, resetAction = null;
 let priorityState = '';
 const hostedMonitor = location.pathname?.endsWith('/api/v1' + pluginFrameSuffix);
 const resetDialog = $('quota-reset');
 let quotaFilter = 'all';
 const filterNames = {all:'All', available:'Available', exhausted:'Exhausted', free:'Free'};
 const activityLimit = 6;
 const systemTheme = matchMedia('(prefers-color-scheme: dark)');
 const reasons = {manual_priority:'Manual priority',ready:'Quota usable',exhausted:'Quota exhausted',stale:'Quota observation is stale',unknown:'Quota unknown',disabled:'Account disabled',free_plan_excluded:'Free plan excluded',identity_changed:'Credential changed; waiting for quota',reset_pending_refresh:'Reset passed; waiting for fresh quota',earliest_reset:'Earliest five-hour reset across all tiers',earliest_five_hour_reset:'Earliest five-hour reset in highest usable tier',quota_unknown_delegate:'Quota unknown; delegated to CPA',near_weekly_reset:'Weekly quota resets soon',usable_unknown_reset:'Usable quota; reset time unknown',tier_quota_unknown_delegate:'Unknown quota in highest usable tier; delegated to CPA',no_usable_quota:'No observed usable quota',no_known_usable_quota:'No known usable quota',provider_not_exclusively_supported:'Not exclusively Codex; delegated to CPA'};
 const earliestReset = () => data.routing_mode === 'earliest_reset';
 const reason = code => reasons[code] || code || 'Not offered / eligibility unknown';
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
  generation++; controller?.abort(); key=''; data=null; routing=null; routingReadAt=null; failures=0; selectedModel=''; manualKey=false; allActivity=false;
  priorityState = '';
  showPriorityMessage('');
  renderPriority();
  resetAction = null;
  if (resetDialog.open) resetDialog.close();
  $('reset-account').textContent = ''; $('reset-message').textContent = '';
  clearTimeout(timer);
  for (const id of ['private','toolbar','signout','health','routing-mode','model-filter','activity-more']) $(id).hidden = true;
  quotaFilter = 'all';
  for (const id of ['accounts','activity','health','routing-mode','coverage','history-note','next-attempt','activity-count','filter-status']) $(id).replaceChildren();
  updateFilterCounts({all:0, available:0, exhausted:0, free:0});
  $('routing-activity').open = false;
  $('model').replaceChildren(node('option','Latest model'));
  $('model').firstChild.value=''; $('search').value=''; $('login').hidden=false;
  $('connection').textContent=message; $('connection').className=message ? 'warning' : ''; $('connection').hidden=!message;
 }
 async function readRouting(signal) {
  // Only Oh My CPA's same-origin plugin host exposes its saved arrangement. The
  // console session authorizes these GETs; never send the CPA management key.
  const options = {signal: AbortSignal.any([signal, AbortSignal.timeout(2500)]), cache:'no-store', credentials:'same-origin', redirect:'error'};
  async function read(path) {
   const url = new URL(location.origin);
   url.pathname = consolePath + path;
   const response = await fetch(url.href, options);
   if (response.status === 401 || response.status === 403) return null;
   if (!response.ok) throw new Error('Routing order not available');
   return response.json();
  }
  const [board, preferences] = await Promise.all([read('/management/routing'), read('/preferences')]);
  if (!Array.isArray(board?.members)) return null;
  const priorities = new Set(), members = new Map(), membersByIndex = new Map(), ranks = new Map();
  for (const [position, member] of board.members.entries()) {
   if (!Number.isInteger(member?.priority)) continue;
   priorities.add(member.priority);
   if (member.kind !== 'credential' || typeof member.id !== 'string' || typeof member.key !== 'string' || typeof member.name !== 'string') continue;
   const {key, name, priority} = member;
   const card = {key, name, priority, position};
   members.set(member.id, card);
   const index = member.weights?.[0]?.auth_index;
   if (typeof index === 'string' && index) membersByIndex.set(index, card);
  }
  const saved = preferences?.preferences?.routing_card_order;
  for (const [key, rank] of Object.entries(saved ?? {})) {
   if (typeof rank === 'string' && /^\d+$/.test(rank) && Number.isSafeInteger(Number(rank))) ranks.set(key, Number(rank));
  }
  return {priorities, members, membersByIndex, ranks};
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
   if (consolePath && (routingReadAt===null || Date.now()-routingReadAt>=30000)) {
    routingReadAt = Date.now();
    try {
     const arrangement = await readRouting(current.signal);
     if (epoch===generation && !current.signal.aborted) routing = arrangement;
    } catch { /* Keep the last saved order on temporary console failures. */ }
   }
   if (epoch!==generation || current.signal.aborted) return;
   const reset = data && data.history.epoch!==next.history.epoch;
   if (!priorityState) showPriorityMessage('');
   priorityState = '';
   data=next;failures=0;render();showTiming(next,reset);$('private').hidden=false;$('toolbar').hidden=false;$('signout').hidden=!manualKey;$('login').hidden=true;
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
  reset: 'Codex reset the limits. Quota will refresh shortly.',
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
  const action = resetAction = {index:a.auth_index, ticket:null, pending:false};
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
  let code;
  try { code = (await resetRequest('POST', action.index, null, action.ticket)).code; }
  catch { code = 'outcome_unknown'; }
  if (resetAction !== action || !resetDialog.open) return;
  action.pending = false;
  action.ticket = null;
  renderResetCredits(); // The pre-confirmation credit list is no longer current.
  showResetResult(code === 'access_rejected' ? 'Management access was rejected.' : resetMessages[code] || resetMessages.outcome_unknown, true);
  load();
 }
 function quotaReading(q, now, title, stale, idle=false) {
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
  const timeLeft = isIdle ? 'Timer not started' : countdown(q.resets_at, now);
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
 const planNames = new Map([['free','Free'],['go','Go'],['plus','Plus'],['pro','Pro'],['team','Team'],['business','Business'],['enterprise','Enterprise'],['edu','Edu']]);
 function accountTitle(a) {
  if (a.email) return displayEmail(a.email);
  // Older snapshots may only have the file name, including Codex's plan suffix.
  const id = a.id;
  const stem = id.replace(/\.json$/i, '');
  const prefix = /^codex-(?:(?:9router-)?[0-9a-f]{8}-)?/i;
  const candidate = prefix.test(stem) ? stem.replace(prefix, '').replace(/-(?:free|plus|pro|team|business|enterprise|edu)$/i, '') : stem;
  return /^[\w.!#$%&'*+\/=?^_`{|}~-]+@(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z0-9]+$/i.test(candidate) ? displayEmail(candidate) : id;
 }
 const modelKey = model => (model || '').trim().toLowerCase().replace(/^codex\//, '');
 function quotaAvailability(a, model, now) {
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
 function routingMember(account) {
  return routing?.membersByIndex.get(account.auth_index) ?? routing?.members.get(account.id);
 }
 function configuredPriority(account, member) {
  return member?.priority ?? (Number.isInteger(account.priority) ? account.priority : null);
 }
 function accountGroups(accounts) {
  // Display tiers stay stable even when routing compares resets across tiers.
  const groups = new Map();
  const priorities = new Set(routing?.priorities);
  for (const account of accounts) {
   const member = routingMember(account);
   const priority = configuredPriority(account, member);
   if (priority !== null) priorities.add(priority);
   if (!groups.has(priority)) groups.set(priority, []);
   groups.get(priority).push({account, member});
  }
  const tiers = [...priorities].sort((a,b) => b-a);
  if (groups.has(null)) tiers.push(null);
  return tiers.flatMap((priority, index) => {
   const group = groups.get(priority);
   if (!group) return [];
   const title = priority === null ? 'Tier unknown' : `Tier ${index + 1}`;
   group.sort((a,b) => {
    const rank = item => routing?.ranks.get(item.member?.key) ?? Infinity;
    const name = item => item.member?.name ?? accountTitle(item.account);
    const position = item => item.member?.position ?? Infinity;
    return rank(a) - rank(b) || name(a).localeCompare(name(b)) || position(a) - position(b) || a.account.id.localeCompare(b.account.id);
   });
   return [{title, priority, accounts: group.map(item => item.account)}];
  });
 }
 function showPriorityMessage(text, error = false) {
  const message = $('priority-message');
  message.className = error ? 'warning' : 'muted';
  message.textContent = text;
 }
 function renderPriority() {
  const preference = data?.manual_priority;
  const index = preference?.auth_index;
  const account = index && data.accounts.find(a => a.auth_index === index);
  $('priority-notice').hidden = !index;
  $('priority-name').textContent = index ? (account ? accountTitle(account) : 'Account not listed') : '';
  const detail = $('priority-detail');
  detail.textContent = '';
  if (!index) return;
  const end = preference.until ? 'Until 5h quota ends at ' + stamp(preference.until) : 'Waiting for timer to start · Until 5h quota ends';
  detail.textContent = 'Router-wide · ' + (preference.paused ? 'Temporarily falling back · ' : '') + end;
  $('priority-clear').setAttribute('aria-disabled', String(Boolean(priorityState)));
 }
 const priorityErrors = new Map([
  ['stale_priority', 'Manual priority changed. Check the latest choice before trying again.'],
  ['not_eligible', 'Account or quota changed. Check the updated row before trying again.'],
  ['priority_unavailable', 'Manual priority is unavailable. Check the router’s private state directory.'],
  ['invalid_request', 'Could not change manual priority. Refresh and try again.'],
 ]);
 async function changePriority(preference, account) {
  if (!key || !preference || preference !== data?.manual_priority || priorityState || (!account && !preference.auth_index)) return;
  const body = {action: account ? 'set' : 'clear', revision: preference.revision};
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
  $('priority-clear').setAttribute('aria-disabled', 'true');
  for (const pin of $('accounts').querySelectorAll('.priority-pin')) pin.setAttribute('aria-disabled', 'true');
  showPriorityMessage(account ? 'Setting manual priority…' : 'Resuming automatic routing…');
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
  const success = account ? 'Manual priority saved.' : 'Automatic routing resumed.';
  showPriorityMessage(saved ? success : priorityErrors.get(result?.code) || 'Could not confirm the change. Check the latest priority before trying again.', !saved);
  load();
 }
 function priorityPin(a, chosen) {
  const preference = data.manual_priority;
  if (!preference || !a.auth_index || (!chosen && !a.priority_key)) return null;
  const pin = node('button', undefined, 'priority-pin');
  pin.type = 'button';
  pin.dataset.priorityId = a.id;
  pin.setAttribute('aria-label', 'Manual priority for ' + accountTitle(a) + ' router-wide until 5h quota ends');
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
   changePriority(preference, chosen ? null : a);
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
 function renderAccount(a, note, record, now) {
  const account = node('article', undefined, 'account');
  account.dataset.accountId = a.id;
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
  const chosen = Boolean(a.auth_index && data.manual_priority?.auth_index === a.auth_index);
  const tags = node('div', undefined, 'account-tags');
  if (meta.length) tags.append(node('p', meta.join(' · '), 'account-meta'));
  if (note && record.decision.auth_id === a.id && a.free_plan_excluded !== true) {
   account.dataset.selected = 'true';
   tags.append(node('span', 'Selected', 'badge'));
  }
  if (exhausted) {
   account.dataset.exhausted = 'true';
   const warning = node('span', '!', 'quota-alert');
   warning.title = 'Quota exhausted';
   warning.setAttribute('role', 'img');
   warning.setAttribute('aria-label', warning.title);
   tags.append(warning);
  }
  const stale = ['stale', 'reset_pending_refresh'].includes(a.availability);
  if (tags.children.length) identity.append(tags);
  account.append(identity);
  const monthly = a.quota?.five_hour_absent;
  if (!monthly) account.append(quotaReading(a.quota?.five_hour, now, '5 hours', stale, a.five_hour_idle === true));
  else account.dataset.monthly = 'true';
  account.append(quotaReading(a.quota?.seven_day, now, monthly ? 'Monthly allowance' : 'Weekly', stale));
  const resets = resetBadge(a, stale);
  if (resets) account.append(resets);
  const pin = priorityPin(a, chosen);
  if (pin) account.append(pin);
  const blocking = w => !stale && w.utilization >= 100 && (!w.resets_at || Date.parse(w.resets_at) > now);
  const model = modelKey(record?.model);
  if (model && (a.quota?.model_windows?.[model] || []).some(blocking)) account.append(node('p', record.model + ' quota limit reached', 'account-notice warning'));
  if (a.last_error) account.append(node('p', 'Quota check failed: ' + a.last_error, 'account-notice bad'));
  // Free accounts are still polled, but neither routing nor warmup uses them.
  if (a.free_plan_excluded === true) return account;
  const route = routingNotice(a, now, exhausted);
  if (route) {
   const notice = node('p', route, 'account-notice routing-notice');
   if (a.routing_status === 'sign_in' || a.routing_status === 'unavailable') notice.className += ' warning';
   account.append(notice);
  }
  // Keep separate warmup evidence, not a second copy of the same CPA wait.
  const check = route ? '' : 'Warmup waiting · account check';
  const end = a.warmup_status === 'account_cooldown' && cooldownTime(a.warmup_cooldown_until, now);
  const sameCooldown = a.routing_status === 'cooldown' && timestamp(a.routing_until) === timestamp(a.warmup_cooldown_until);
  const idleReason = a.five_hour_idle && !stale && !exhausted ? {
   quota_blocked: 'Warmup waiting · quota unavailable',
   traffic_in_flight: 'Warmup waiting · this account is busy',
   warmup_paused: 'Automatic warmup is paused',
   warmup_skipped: 'Warmup skipped · account or traffic changed', credential_unavailable: route ? '' : 'Warmup skipped · account unavailable',
   account_cooldown: end && !sameCooldown ? 'Warmup waiting · account cooldown until ' + end : check,
   model_unavailable: 'Warmup skipped · model unavailable', cpa_unavailable: route ? '' : 'Warmup delayed · Check CPA access and account status'
  }[a.warmup_status] : '';
  const timerActive = !stale && !a.five_hour_idle && Date.parse(a.quota?.five_hour?.resets_at) > now;
  const warmupNotice = {
   sent: 'Warmup sent · checking timer', checking: 'Warmup checking · waiting for timer',
   window_active: timerActive ? 'Timer running · warmup not confirmed' : '',
   identity_unclear: 'Warmup skipped · account identity unclear',
   refused: 'Warmup couldn’t start timer · request refused', not_confirmed: 'Warmup couldn’t confirm timer'
  }[a.warmup_status] || idleReason;
  if (warmupNotice) account.append(node('p', warmupNotice, a.warmup_status === 'refused' ? 'account-notice warning' : 'account-notice muted'));
  return account;
 }
 function render() {
  if (!data) return;
  const focusedPin = document.activeElement?.dataset?.priorityId;
  const focusedReset = document.activeElement?.dataset?.resetIndex;
  const focusedClear = document.activeElement === $('priority-clear');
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
  const record = h.decisions.find(r => !selectedModel || r.model === selectedModel);
  const notes = new Map((record?.decision?.candidates || []).map(c => [c.auth_id,c]));
  const mode = $('routing-mode');
  mode.textContent = earliestReset() ? 'Earliest reset' : 'Tier priority';
  mode.hidden = false;
  const health = $('health');
  health.textContent = data.list_error ? 'Account list unavailable' : ({
   healthy: `${data.fresh_accounts}/${data.total_accounts} fresh`,
   starting: 'Checking quota…', no_accounts: '', degraded: 'Needs attention', failed: 'Quota checks failed',
  }[data.state] || '');
  if (data.warmup_error) health.textContent = [health.textContent, 'Warmup paused'].filter(Boolean).join(' · ');
  if (['near_weekly_reset_then_tier_then_five_hour_reset','near_weekly_reset_then_earliest_reset'].includes(data.selection_policy)) {
   const hours = data.weekly_reset_priority_hours;
   const windowLabel = Number.isInteger(hours) && hours >= 1 && hours <= 48 ? ' ' + hours + 'h' : '';
   mode.textContent += ' · Weekly priority' + windowLabel;
  }
  health.className = data.state === 'failed' ? 'bad' : data.state === 'healthy' && !data.warmup_error ? 'good' : 'warning';
  health.hidden = !health.textContent;
  $('coverage').hidden = !(data.accounts_truncated || record?.truncated);
  $('coverage').textContent = `${data.accounts_truncated||0} accounts and ${record?.truncated||0} candidate details omitted by safety limits.`;
  const search = $('search').value.trim().toLowerCase();
  const counts = {all:0, available:0, exhausted:0, free:0};
  const list = $('accounts');
  $('long-window').textContent = data.accounts.some(a => a.quota?.five_hour_absent) ? 'Week / month' : 'Weekly left';
  let shown = 0;
  const sections = accountGroups(data.accounts).flatMap(({title, priority, accounts}) => {
   const rows = [];
   for (const a of accounts) {
    if (!a.id.toLowerCase().includes(search) && !a.email?.toLowerCase().includes(search) && !accountTitle(a).toLowerCase().includes(search)) continue;
    const group = quotaGroup(a, record?.model, now);
    counts.all++;
    if (group) counts[group]++;
    if (quotaFilter !== 'all' && quotaFilter !== group) continue;
    rows.push(renderAccount(a, notes.get(a.id), record, now));
   }
   if (!rows.length) return [];
   shown += rows.length;
   const section = node('section', undefined, 'account-tier');
   const heading = node('h2', title);
   if (!earliestReset() && priority !== null) heading.append(node('span', ' (Priority ' + priority + ')', 'tier-priority'));
   section.append(heading, ...rows);
   return [section];
  });
  updateFilterCounts(counts);
  const filterStatus = shown + (shown === 1 ? ' account shown' : ' accounts shown');
  if ($('filter-status').textContent !== filterStatus) $('filter-status').textContent = filterStatus;
  list.replaceChildren(...sections);
  if (focusedPin) {
   const pin = [...list.querySelectorAll('.priority-pin')].find(button => button.dataset.priorityId === focusedPin);
   (pin || $('filter-' + quotaFilter)).focus({preventScroll:true});
  } else if (focusedReset) {
   const reset = [...list.querySelectorAll('.reset-badge')].find(button => button.dataset.resetIndex === focusedReset);
   (reset || $('filter-' + quotaFilter)).focus({preventScroll:true});
  } else if (focusedClear && $('priority-notice').hidden) $('filter-' + quotaFilter).focus();
  if (!shown) empty(list, search ? 'No accounts match this search and filter.' : {
   all:'No Codex accounts discovered.', available:'No accounts with usable quota.',
   exhausted:'No accounts with confirmed quota exhaustion.', free:'No confirmed Free accounts.',
  }[quotaFilter]);
  renderActivity();
 }
 function renderActivity() {
  if (!data) return;
  const h = data.history;
  const accounts = new Map(data.accounts.map(a => [a.id, a]));
  const labelFor = id => id ? accountTitle(accounts.get(id) || {id}) : '';
  const events = h.decisions.filter(r => !selectedModel || r.model === selectedModel).map(r => ({
   kind: r.decision.auth_id ? 'selected' : 'delegated',
   title: r.decision.auth_id ? `Selected ${labelFor(r.decision.auth_id)}` : 'CPA decided',
   detail: [r.model, reason(r.decision.reason)].filter(Boolean).join(' · '),
   time: r.at, sequence: r.sequence, accountId: r.decision.auth_id || '', count: 1,
  }));
  for (const i of h.incidents) {
   const recovered = i.code === 'recovered';
   const name = labelFor(i.account);
   const subject = i.kind === 'quota' ? 'Quota check' : i.kind === 'roster' ? 'Account list' : 'Quota worker';
   events.push({
    kind: recovered ? 'recovered' : 'issue',
    title: `${subject} ${recovered ? 'recovered' : 'failed'}`,
    detail: [name, i.count > 1 ? `×${i.count}` : '', recovered ? '' : i.code].filter(Boolean).join(' · '),
    time: i.last_at || i.at, sequence: i.sequence,
   });
  }
  events.sort((a,b) => Date.parse(b.time) - Date.parse(a.time) || b.sequence - a.sequence);
  const items = [];
  for (const event of events) {
   const last = items.at(-1);
   if (event.count && last?.kind === event.kind && last.accountId === event.accountId && last.detail === event.detail) last.count++;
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
   if (item.detail) label.append(node('p', item.detail, 'detail'));
   const date = new Date(item.time);
   const time = node('time', Number.isFinite(date.getTime()) ? date.toLocaleTimeString([], {hour:'2-digit', minute:'2-digit'}) : '—');
   time.dateTime = item.time || '';
   time.title = stamp(item.time);
   row.append(dot, label, time);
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
 $('login').addEventListener('submit',event=>{event.preventDefault();generation++;key=$('key').value.trim();manualKey=Boolean(key);$('key').value='';failures=0;load();});
 const help = $('monitor-help');
 $('open-help').addEventListener('click',()=>{
  if (help.open) return;
  help.showModal();
  $('help-content').scrollTop = 0;
 });
 help.addEventListener('close',()=>$('open-help').focus());
 $('priority-clear').addEventListener('click', () => changePriority(data?.manual_priority));
 $('reset-confirm').addEventListener('click', confirmReset);
 $('reset-close').addEventListener('click', () => { if (!resetAction?.pending) resetDialog.close(); });
 resetDialog.addEventListener('cancel', event => { if (resetAction?.pending) event.preventDefault(); });
 resetDialog.addEventListener('close', () => {
  const index = resetAction?.index;
  resetAction = null;
  const button = [...$('accounts').querySelectorAll('button')].find(b => b.dataset.resetIndex === index);
  (button || $('refresh')).focus();
 });
 $('refresh').addEventListener('click',()=>{routingReadAt=null;load();});
 $('signout').addEventListener('click',()=>{controller?.abort();disconnect('Key forgotten for this page. Connect again to continue.');$('key').focus();});
 $('search').addEventListener('input',render);$('model').addEventListener('change',()=>{selectedModel=$('model').value;render();});
 for (const filter of Object.keys(filterNames)) $('filter-' + filter).addEventListener('click',()=>{
  if (quotaFilter !== filter) { quotaFilter = filter; render(); }
 });
 $('activity-more').addEventListener('click',()=>{allActivity=!allActivity;renderActivity();});
 systemTheme.addEventListener('change',setTheme);
 document.addEventListener('visibilitychange',()=>{clearTimeout(timer);if(document.hidden)controller?.abort(hiddenAbort);else {routingReadAt=null;load();}});
 try{if(parent!==window)new MutationObserver(setTheme).observe(parent.document.documentElement,{attributes:true,attributeFilter:['data-theme','data-theme-mode']});}catch{}
 setTheme();key=inheritedKey();if(key)load();else disconnect('');
})();
