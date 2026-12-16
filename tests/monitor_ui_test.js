// Focused browser-controller regression using only Node's standard library.
// Real Chrome/CPA/OMC acceptance is separate; this tests abort/logout races and
// standalone observer recursion without introducing a browser framework.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
class Element {
  constructor(tag = 'div') { this.tagName = tag; this.children = []; this.handlers = {}; this.value = ''; this.hidden = false; this.dataset = {}; this.attributes = {}; this._text = ''; }
  set textContent(value) { this._text = String(value); this.children = []; }
  get textContent() { return this._text + this.children.map(c => c.textContent).join(''); }
  append(...children) { this.children.push(...children); }
  replaceChildren(...children) { this.children = children; this._text = ''; }
  get firstChild() { return this.children[0]; }
  querySelector(tag) { return this.findAll(tag)[0]; }
  querySelectorAll(selector) { return this.findAll(selector); }
  findAll(selector) { return this.children.flatMap(c => [...((selector.startsWith('.') ? c.className === selector.slice(1) : c.tagName === selector) ? [c] : []), ...c.findAll(selector)]); }
  addEventListener(type, fn) { this.handlers[type] = fn; }
  setAttribute(k,v) { this.attributes[k] = v; }
  getAttribute(k) { return this.attributes[k] ?? null; }
  focus() { this.focused = true; }
  showModal() { this.open = true; }
  close() { this.open = false; this.handlers.close?.(); }
  click() { this.handlers.click?.({preventDefault(){}}); }
}
async function main() {
  const ids = new Map(); const element = id => { if (!ids.has(id)) ids.set(id,new Element()); return ids.get(id); };
  let requests = [], observations = 0, writes = 0, color = 'dark', nextTimer = 0;
  const timers = new Map();
  const document = { hidden:false,documentElement:new Element(),createElement:tag=>new Element(tag),createElementNS:(_,tag)=>new Element(tag),getElementById:element,addEventListener(type,fn){this[type]=fn;} };
  const context = { document, URL, Uint8Array, TextEncoder, TextDecoder, atob, AbortController, AbortSignal, Date, JSON, console,
    localStorage:{getItem(){return null;},setItem(){writes++;}}, location:{origin:'http://fixture',host:'fixture'},
    MutationObserver:class {observe(){observations++;}}, matchMedia:()=>({get matches(){return color==='dark';},addEventListener(type,fn){document.themeChange=fn;}}),
    setTimeout(fn,delay){timers.set(++nextTimer,{fn,delay});return nextTimer;},
    clearTimeout(id){timers.delete(id);},
    fetch(url,options){return new Promise(resolve=>requests.push({url,options,resolve}));},
  };
  context.window=context; context.parent=context;
  vm.runInNewContext(fs.readFileSync(require('node:path').join(__dirname,'../web/monitor.js'),'utf8'),context);
  assert.equal(observations,0,'standalone must not observe itself');
  assert.equal(document.documentElement.dataset.theme,'dark');
  color='light';document.themeChange();
  assert.equal(document.documentElement.dataset.theme,'light','follows browser preference');
  const submit=key=>{element('key').value=key;element('login').handlers.submit({preventDefault(){}});};
  const tick=()=>new Promise(resolve=>setImmediate(resolve));
  const guide = fs.readFileSync(require('node:path').join(__dirname,'../web/monitor.html'),'utf8').match(/<dialog id="monitor-help"[\s\S]*?<\/dialog>/)?.[0];
  assert.ok(guide, 'the guide is included in the dashboard');
  assert.match(guide, /Weekly reset priority on:[\s\S]*?12 hours[\s\S]*?A lower tier can go first/);
  assert.match(guide, /Tier priority[\s\S]*?highest usable tier[\s\S]*?five-hour quota resets soonest/);
  assert.match(guide, /If B hits its five-hour limit, use A/);
  assert.match(guide, /<code>weekly_reset_priority_hours<\/code>\) to a whole number from 1 to 48/);
  assert.match(guide, /<form method="dialog"><button type="submit" autofocus>Close/);
  assert.match(guide, /id="help-content"[^>]*tabindex="0"[^>]*role="region"[^>]*aria-label=/);
  assert.ok(guide.includes('Only <strong>Use 1 reset credit</strong> spends a credit'));
  const docs = fs.readFileSync(require('node:path').join(__dirname,'../docs/monitor.md'),'utf8');
  for (const source of [guide, docs]) {
    assert.match(source, /Routing mode[\s\S]*Tier priority[\s\S]*Earliest reset/);
    assert.match(source, /exactly at the cutoff counts/);
    assert.match(source, /never breaks ties/);
    assert.match(source, /Exact ties use the .*account ID/);
    assert.match(source, /matching CPA build.*loopback.*warmup_cpa_url.*warmup_state_dir/);
    assert.match(source, /Manual priority[\s\S]*router-wide[\s\S]*Resume automatic/);
    assert.match(source, /pinned by the caller/);
    assert.match(source, /5h quota left[\s\S]*Weekly left[\s\S]*Below each bar,[^\n]*Resets in 22m/);
    assert.match(source, /Waiting for timer to start/);
    assert.match(source, /Temporarily falling back/);
    assert.match(source, /unsupported model[\s\S]*without clearing the preference/);
    assert.match(source, /warmup_state_dir.*warmup can be off/);
    assert.match(source, /not proof of which account served the request/);
    assert.match(source, /no test prompt and spends no reset credit/);
    assert.match(source, /When quota is exhausted, the warning icon and reset time replace routine routing and warmup waits/);
    assert.match(source, /Routing · On hold until/);
    assert.match(source, /Quota checks continue.*Free exclusion ends automatically/);
    assert.match(source, /only if normal routing selects it/);
    assert.match(source, /two fresh checks show no use/);
    assert.match(source, /up to 3 seconds total/);
    assert.match(source, /A weekly reset alone does not trigger warmup/);
    assert.match(source, /After three failed checks in a row, .*Warmup delayed · Check CPA access and account status/);
    assert.match(source, /retry once, 10–20 minutes later/);
    assert.doesNotMatch(source, /catch-up|legacy|previous attempt before upgrade|no warmup attempt left/i);
  }
  const help = element('monitor-help'), helpButton = element('open-help');
  element('help-content').scrollTop = 80;
  helpButton.click();
  assert.equal(help.open, true);
  assert.equal(element('help-content').scrollTop, 0);
  assert.equal(requests.length, 0, 'help opens without credentials and does not fetch account data');
  help.open = false;
  help.handlers.close();
  assert.equal(helpButton.focused, true, 'closing help restores focus');
  submit('secret');assert.equal(requests.length,1);assert.equal(element('key').value,'');
  element('refresh').click();assert.equal(requests.length,1,'one request in flight');
  element('signout').click();assert.equal(requests[0].options.signal.aborted,true);
  const snapshot={version:'0.2.0',server_time:new Date().toISOString(),mode:'active',state:'healthy',accounts:[],total_accounts:0,fresh_accounts:0,picks:0,routed:0,poll_interval:'1m0s',history:{epoch:'one',started_at:new Date().toISOString(),decisions:[],incidents:[],decision_evictions:0,incident_evictions:0,candidate_truncations:0}};
  requests[0].resolve({ok:true,status:200,json:async()=>snapshot});await tick();
  assert.equal(element('private').hidden,true,'late response must not restore logged-out diagnostics');
  assert.equal(element('history-note').textContent,'');
  const now=Date.parse(snapshot.server_time), after=minutes=>new Date(now+minutes*60000).toISOString();
  const quota = {plan_type:'plus',five_hour:{utilization:20,resets_at:after(19)},seven_day:{utilization:62,resets_at:after(2*1440+4*60)},model_windows:{'gpt-example':[{utilization:100,resets_at:after(-1)}]}};
  const populated = {...snapshot, selection_policy:'near_weekly_reset_then_tier_then_five_hour_reset', weekly_reset_priority_hours:24, total_accounts:4, fresh_accounts:3, history:{...snapshot.history, decisions:[{model:'gpt-example', at:snapshot.server_time, sequence:1, decision:{auth_id:'primary', reason:'near_weekly_reset', candidates:[{auth_id:'primary', priority:20, reason:'ready'}]}}]}, accounts:[
    {id:'primary', availability:'ready', next_refresh:after(2), quota:{...quota,read_at:after(-56/60),five_hour:{utilization:0,resets_at:after(300)}}, five_hour_idle:true, warmup_status:'traffic_in_flight'},
    {id:'cached', five_hour_idle:true, availability:'stale', next_refresh:after(1), last_error:'quota_http_503', quota:{read_at:after(-6),five_hour:{utilization:0,resets_at:after(131)}}, warmup_status:'<unexpected status>'},
    {id:'monthly', availability:'ready', next_refresh:'0001-01-01T00:00:00Z', quota:{five_hour_absent:true,seven_day:{utilization:76}}},
    {id:'unread', availability:'unknown', warmup_status:'identity_unclear'},
  ]};
  submit('secret');requests[1].resolve({ok:true,status:200,json:async()=>populated});await tick();
  assert.equal(element('private').hidden,false);
  const list=element('accounts'), cards=()=>list.findAll('article');
  const cardIds=()=>cards().map(c=>c.dataset.accountId);
  assert.deepEqual(list.findAll('progress').map(bar=>[bar.value,bar.dataset.tone]),[[100,'cached'],[24,'critical'],[100,'good'],[38,'low']]);
  assert.equal(cards()[3].findAll('progress').length,0,'unknown is not 0%');
  assert.match(cards()[1].textContent,/Monthly allowance/);
  assert.doesNotMatch(cards()[1].textContent,/Weekly/);
  assert.match(cards()[2].textContent,/Weekly/);
  assert.doesNotMatch(list.textContent,/Long window/);
  assert.doesNotMatch(cards()[1].textContent,/5 hours/);
  assert.match(cards()[2].textContent,/Selected/);
  assert.equal(element('routing-mode').textContent,'Tier priority · Weekly priority 24h','default mode uses tiers');
  assert.equal(element('health').textContent,'3/4 fresh');
  assert.match(element('activity').textContent,/Weekly quota resets soon/);
  assert.doesNotMatch(element('activity').textContent,/within 12 hours/);
  assert.doesNotMatch(cards()[2].textContent,/Quota usable|Last offered/);
  assert.match(list.textContent,/Timer not started/);
  assert.match(list.textContent,/Warmup waiting · this account is busy/);
  assert.match(cards()[3].textContent,/Warmup skipped · account identity unclear/);
  assert.doesNotMatch(cards()[0].textContent,/Timer not started/,'stale evidence never gets the idle label');
  const timersShown = list.findAll('.quota-caption').filter(c=>c.getAttribute('role')==='timer');
  assert.deepEqual(timersShown.map(c=>[c.textContent,c.getAttribute('aria-label')]),[
    ['Resets in 2h 11m','5 hours resets in 2h 11m'],
    ['Resets in 2d 4h','Weekly resets in 2d 4h'],
  ]);
  assert.match(cards()[2].textContent,/Reset passed; waiting for fresh quota/);
  assert.equal(element('filter-available').getAttribute('aria-label'),'Available (1)','only the monthly account is available; the elapsed model limit awaits evidence');
  assert.equal(element('model-filter').hidden,true);
  assert.equal(element('long-window').textContent,'Week / month');
  assert.equal(element('signout').hidden,false);
  assert.equal(element('activity').children.length,1,'latest selection is not rendered twice');
  assert.equal(element('history-note').hidden,true);
  const timing = 'Last read: 56s ago';
  assert.equal(element('next-attempt').textContent,'Next attempt: ' + new Date(after(1)).toLocaleString());
  assert.equal(element('connection').textContent,timing);
  assert.equal(list.findAll('details').length,0,'account cards do not have a Details toggle');
  assert.match(cards()[0].textContent,/Quota check failed: quota_http_503/);
  assert.doesNotMatch(list.textContent,/unexpected status|gpt-example quota limit reached/);
  element('filter-available').click();
  assert.equal(element('connection').textContent,timing,'filters must not change the shared timing');
  element('filter-all').click();
  const current = {availability:'ready', quota:{...quota,model_windows:{}}};
  const recovery = {...populated, accounts:[
    {...current, id:'checking', routing_status:'checking'},
    {...current, id:'trial', routing_status:'trial_ready', five_hour_idle:true, warmup_status:'awaiting_idle'},
    {...current, id:'running', routing_status:'trial_running'},
    {...current, id:'login', routing_status:'sign_in'},
    {...current, id:'blocked', routing_status:'unavailable', five_hour_idle:true, warmup_status:'credential_unavailable'},
    {...current, id:'elapsed', routing_status:'cooldown', routing_until:after(0)},
    {...current, id:'no-time', routing_status:'cooldown', routing_until:'invalid'},
    {...current, id:'unknown-code', routing_status:'<unexpected status>', routing_until:after(40)},
    {...current, id:'cooling', routing_status:'cooldown', routing_until:after(40)},
    {...current, id:'also-cooling', routing_status:'cooldown', routing_until:after(40), five_hour_idle:true, warmup_status:'account_cooldown', warmup_cooldown_until:after(40)},
    {...current, id:'busy', routing_status:'checking', five_hour_idle:true, warmup_status:'traffic_in_flight'},
    {...current, id:'attempted', five_hour_idle:true, warmup_status:'already_attempted'},
    {...current, id:'persistent-check', five_hour_idle:true, warmup_status:'cpa_unavailable'},
    {...current, id:'idle-check', five_hour_idle:true, warmup_status:'awaiting_idle'},
    {...current, id:'five-empty', availability:'exhausted', quota:{...current.quota, five_hour:{utilization:100,resets_at:after(40)}}, routing_status:'cooldown', routing_until:after(40)},
    {...current, id:'weekly-empty', availability:'exhausted', quota:{...current.quota, seven_day:{utilization:100,resets_at:after(60)}}, five_hour_idle:true, warmup_status:'account_cooldown', warmup_cooldown_until:after(40)},
    {...current, id:'login-empty', availability:'exhausted', routing_status:'sign_in'},
    {...populated.accounts[0], id:'exhausted-warmup', routing_status:'cooldown', routing_until:after(40), warmup_status:'quota_blocked', availability:'exhausted', quota:{...populated.accounts[0].quota, seven_day:{utilization:100,resets_at:after(60)}}},
    {...populated.accounts[0], id:'warmup-model-quota', warmup_status:'quota_blocked', quota:{...populated.accounts[0].quota, model_windows:{'warmup-model':[{utilization:100,resets_at:after(60)}]}}},
    {...populated.accounts[0], id:'warmup-cooldown', warmup_status:'account_cooldown', warmup_cooldown_until:after(40)},
    {...populated.accounts[0], id:'warmup-unavailable', warmup_status:'credential_unavailable'},
    ...populated.accounts.slice(1),
  ]};
  element('refresh').click();requests[2].resolve({ok:true,status:200,json:async()=>recovery});await tick();
  const card = id => cards().find(c=>c.dataset.accountId===id);
  const labels = {checking:'Checking recovery', trial:'Waiting for a normal request', running:'Trying a normal request', login:'Sign-in required', blocked:'Unavailable in CPA', elapsed:'Checking with CPA', 'no-time':'Checking with CPA'};
  for (const [id, label] of Object.entries(labels)) {
    assert.ok(card(id).textContent.includes(id === 'login' ? label : 'Routing · ' + label));
    assert.doesNotMatch(card(id).textContent,/Ready|failure|failed|warmup|cooldown until/i);
    assert.ok(guide.toLowerCase().includes(label.toLowerCase()) && docs.toLowerCase().includes(label.toLowerCase()));
  }
  assert.doesNotMatch(card('unknown-code').textContent,/Routing|unexpected status/);
  assert.doesNotMatch(card('attempted').textContent,/warmup/i);
  assert.match(card('busy').textContent,/Routing · Checking recovery.*Warmup waiting · this account is busy/);
  assert.doesNotMatch(card('idle-check').textContent,/Warmup waiting|Warmup delayed/);
  assert.match(card('persistent-check').textContent,/Warmup delayed · Check CPA access and account status/);
  assert.doesNotMatch(list.textContent,/Warmup waiting · router check/);
  assert.match(card('login-empty').textContent,/Sign-in required/);
  assert.doesNotMatch(list.textContent,/Warmup queued|previous attempt before upgrade/);
  assert.equal(element('activity-count').textContent,'','routing waits are not recorded as failures');
  const exhaustedWarmup = cards().find(card=>card.dataset.accountId==='exhausted-warmup');
  assert.equal(exhaustedWarmup.dataset.exhausted,'true');
  assert.equal(exhaustedWarmup.findAll('span').find(el=>el.className==='quota-alert').attributes['aria-label'],'Quota exhausted');
  for (const id of ['five-empty','weekly-empty','exhausted-warmup']) {
    assert.equal(card(id).dataset.exhausted,'true');
    assert.doesNotMatch(card(id).textContent,/Routing ·|Warmup waiting|cooldown/);
    assert.ok(card(id).findAll('progress').some(bar=>bar.value===0));
  }
  assert.match(card('five-empty').textContent,/40m/);
  const unmarkedWarmup = cards().find(card=>card.dataset.accountId==='warmup-model-quota');
  assert.notEqual(unmarkedWarmup.dataset.exhausted,'true');
  assert.match(unmarkedWarmup.textContent,/Warmup waiting · quota unavailable/);
  const cooldown = cards().find(card=>card.dataset.accountId==='warmup-cooldown');
  const retryTime = new Date(after(40)).toLocaleTimeString([], {hour:'2-digit', minute:'2-digit'});
  assert.match(cooldown.textContent,/Warmup waiting · account cooldown until /);
  assert.ok(cooldown.textContent.endsWith(retryTime));
  for (const id of ['cooling','also-cooling']) {
    assert.match(card(id).textContent,/Routing · On hold until /);
    assert.ok(card(id).textContent.endsWith(retryTime));
    assert.doesNotMatch(card(id).textContent,/Warmup waiting|Ready/);
  }
  element('filter-available').click();
  assert.ok(card('login') && card('cooling') && !card('exhausted-warmup'), 'quota filters do not infer CPA eligibility');
  element('filter-exhausted').click();
  assert.ok(card('exhausted-warmup') && !card('cooling'));
  element('filter-all').click();
  helpButton.click();help.close();
  assert.equal(requests.length,3,'routing status, help and filters use only the existing snapshot');
  assert.doesNotMatch(cooldown.textContent,/account unavailable/);
  assert.match(cards().find(card=>card.dataset.accountId==='warmup-unavailable').textContent,/Warmup skipped · account unavailable/);
  const named = {...populated, accounts:[
    {id:'codex-9router-527e014a-alex+work@example.test.json', availability:'exhausted', quota:{...quota, other_windows:[{utilization:100,resets_at:after(10)}], model_windows:{'gpt-example':[{utilization:100,resets_at:after(3)}]}}, priority:0, warmup_status:'confirmed'},
    {id:'codex-abcd1234-different@example.test-plus.json', email:'alex+work@example.test', availability:'ready', quota:{...quota, model_windows:{}}, priority:10, warmup_status:'refused'},
    {id:'codex-12345678-non-email.json', availability:'unknown'},
    {id:'codex-aabb1234-other@example.test-free.json', email:'user-name@googlemail.com', availability:'ready', free_plan_excluded:true, priority:20, quota:{plan_type:'free',five_hour_absent:true,seven_day:{utilization:0,resets_at:after(1440)}}, routing_status:'cooldown', routing_until:after(40), warmup_status:'refused'},
  ]};
  element('refresh').click();requests[3].resolve({ok:true,status:200,json:async()=>named});await tick();
  assert.deepEqual(list.findAll('h3').map(title=>title.textContent), ['user-name@gmail.com','alex+work@example.test','alex+work@example.test','codex-12345678-non-email.json']);
  assert.deepEqual(list.findAll('h2').map(title=>title.textContent), ['Tier 1 (Priority 20)','Tier 2 (Priority 10)','Tier 3 (Priority 0)','Tier unknown']);
  assert.match(cards()[2].children[0].textContent,/Plus/);
  assert.match(cards()[0].children[0].textContent,/Free/);
  assert.ok(cards().every(card=>!card.textContent.includes('Priority')));
  assert.match(list.textContent,/19m/);
  assert.match(cards()[1].textContent,/Warmup couldn’t start timer · request refused/);
  assert.match(cards()[2].textContent,/19m/,'confirmed warmup still shows the normal reset timer');
  assert.doesNotMatch(cards()[2].textContent,/warmup/i,'confirmed warmup does not add a notice');
  assert.doesNotMatch(cards()[2].textContent,/Other quota limit reached/);
  assert.match(cards()[2].textContent,/gpt-example quota limit reached/);
  assert.equal(cards()[2].dataset.exhausted,'true');
  assert.equal(cards()[2].findAll('span').find(el=>el.className==='quota-alert').attributes['aria-label'],'Quota exhausted');
  assert.doesNotMatch(cards()[2].textContent,/Quota exhausted/);
  const filters = ['all','available','exhausted','free'].map(name=>element('filter-'+name));
  assert.deepEqual(filters.map(el=>el.getAttribute('aria-label')), ['All (4)','Available (1)','Exhausted (1)','Free (1)']);
  const savedRequests = requests.length;
  filters[3].click();
  assert.equal(filters[3].getAttribute('aria-pressed'),'true');
  assert.equal(cards().length,1);
  assert.doesNotMatch(list.textContent,/Excluded from automatic routing and warmup/);
  assert.match(list.textContent,/Monthly allowance/);
  assert.equal(list.findAll('progress')[0].value,100);
  assert.doesNotMatch(list.textContent,/Routing ·|On hold|Warmup couldn’t/);
  filters[2].click();
  assert.deepEqual(cardIds(),[named.accounts[0].id]);
  assert.equal(list.findAll('h2')[0].textContent,'Tier 3 (Priority 0)','filters do not renumber tiers');
  filters[1].click();
  assert.deepEqual(cardIds(),[named.accounts[1].id]);
  element('search').value='gMaIL'; element('search').handlers.input();
  assert.deepEqual(filters.map(el=>el.getAttribute('aria-label')), ['All (1)','Available (0)','Exhausted (0)','Free (1)']);
  assert.match(list.textContent,/No accounts match this search and filter/);
  filters[3].click(); assert.match(list.textContent,/user-name@gmail.com/);
  element('search').value=''; element('search').handlers.input();
  filters[0].click(); assert.equal(cards().length,4);
  assert.equal(requests.length,savedRequests,'account filters must only read cached data');
  const history={...named.history,decisions:[...named.history.decisions,...Array.from({length:7},(_,i)=>({model:'another-model',sequence:i+2,at:after(i),decision:{reason:`fixture_reason_${i===6?5:i}`}}))],incidents:[{kind:'quota',code:'quota_http_503',at:after(-2),last_at:after(8),sequence:1,account:named.accounts[0].id}]};
  element('refresh').click();requests[4].resolve({ok:true,status:200,json:async()=>({...named,history})});await tick();
  assert.equal(list.findAll('details').length,0,'refresh does not reintroduce Details');
  const activity=element('activity');
  assert.equal(activity.children.length,6);
  assert.equal(activity.children[0].dataset.kind,'issue','sort coalesced incidents by latest occurrence');
  assert.equal(element('model-filter').hidden,false);
  assert.match(activity.children[1].textContent,/×2/,'consecutive identical routing decisions are grouped');
  element('activity-more').click();assert.equal(activity.children.length,8);
  element('activity-more').click();assert.equal(activity.children.length,6);
  element('refresh').click();requests[5].resolve({ok:false,status:403});await tick();
  assert.equal(list.findAll('progress').length,0,'forbidden removes previous quota indicators');
  assert.equal(element('private').hidden,true);assert.equal(element('history-note').textContent,'');assert.equal(element('model').textContent,'Latest model');assert.equal(element('activity').children.length,0);
  assert.equal(writes,0,'must not persist entered key');
  submit('secret');document.hidden=true;document.visibilitychange();assert.equal(requests[6].options.signal.aborted,true,'hidden page aborts');
  document.hidden=false;document.visibilitychange();
  assert.equal(requests.length,7,'wait for the previous request to settle before resuming');
  requests[6].resolve({ok:true,status:200,json:async()=>snapshot});await tick();assert.equal(element('private').hidden,true);
  assert.equal(requests.length,8,'quickly returning visible starts a fresh read');
  requests[7].resolve({ok:true,status:200,json:async()=>snapshot});await tick();
  assert.equal(element('private').hidden,false);
  assert.deepEqual([...timers.values()].map(timer=>timer.delay),[5000],'a visible tab keeps refreshing');
  document.hidden=true;document.visibilitychange();
  assert.equal(timers.size,0,'hidden tab cancels its refresh timer');
  assert.equal(requests.length,8);
  document.hidden=false;document.visibilitychange();
  assert.equal(requests.length,9,'returning visible reads immediately');
  assert.equal(element('connection').textContent,'Last read: Not yet');
  assert.equal(element('next-attempt').textContent,'Next attempt: Not scheduled');
  const resetView = {...snapshot, accounts:[
    {id:'first.json', auth_index:'first', can_check_resets:true, availability:'ready', quota:{...quota, read_at:after(-1), reset_credits_available:1}},
    {id:'empty.json', auth_index:'empty', can_check_resets:true, availability:'ready', quota:{...quota, read_at:after(-1), reset_credits_available:0}},
    {id:'unknown.json', auth_index:'unknown', can_check_resets:true, availability:'ready', quota:{...quota, read_at:after(-1)}},
  ]};
  const respond = (i, result) => requests[i].resolve({ok:true,status:200,json:async()=>result});
  respond(8, resetView);await tick();
  const badges = list.findAll('button').filter(b => b.className === 'reset-badge');
  assert.deepEqual(badges.map(b=>b.textContent).sort(), ['0','1','?']);
  assert.ok(cards().every(card=>card.findAll('.reset-badge').length === 1),'one credit count per account row');
  assert.equal(list.findAll('.reset-line').length,0,'no extra footer');
  assert.ok(badges.some(b=>b.getAttribute('aria-label').includes('Reset credits not reported')));
  const reset = () => list.findAll('button').find(b => b.getAttribute('aria-label') === 'Reset limits for first.json · 1 reset credit left');
  reset().click();
  assert.match(requests[9].url,/reset-credits\?auth_index=first&observed_at=\d+$/);
  assert.equal(requests[9].options.method,'GET');
  const expiry = mins => new Date(Date.now()+mins*60_000).toISOString();
  const soon = expiry(3*1440+8*60+10), later = expiry(10*1440+60+10), past = expiry(-1440);
  const creditRows = () => element('reset-credit-list').children;
  respond(9,{code:'ready',available_count:2,ticket:'synthetic-token',credits:[
    {status:'available',expires_at:soon,use_next:true}, {status:'available',expires_at:later},
    {status:'expired',expires_at:past}, {status:'redeemed'},
  ]});await tick();
  assert.match(element('reset-message').textContent,/2 reset credits left.*use one credit/);
  assert.equal(creditRows().length,4);
  assert.match(creditRows()[0].textContent,/AvailableUsed next.*3 days and 8 hours left/);
  assert.match(creditRows()[1].textContent,/10 days and 1 hour left/);
  assert.equal(creditRows()[0].findAll('time')[0].dateTime,soon);
  assert.equal(creditRows()[1].findAll('time')[0].dateTime,later);
  assert.match(creditRows()[2].textContent,/Expired/);
  assert.match(creditRows()[3].textContent,/Used.*No expiry reported/);
  element('reset-close').click();
  assert.equal(requests.length,10,'Cancel did not consume a credit');
  assert.equal(reset().focused,true);
  reset().click();respond(10,{code:'ready',available_count:1,ticket:'fresh-token',credits:[{status:'available',expires_at:expiry(75),use_next:true}]});await tick();
  assert.match(creditRows()[0].textContent,/1 hour left/);
  element('reset-confirm').click();element('reset-confirm').click();
  assert.equal(requests.length,12,'double click only submits once');
  assert.equal(requests[11].options.method,'POST');
  assert.deepEqual(JSON.parse(requests[11].options.body),{ticket:'fresh-token'});
  respond(11,{code:'outcome_unknown'});await tick();
  assert.match(element('reset-message').textContent,/Could not confirm the reset/);
  assert.equal(requests[12].options.method,undefined,'only the monitor is refreshed');
  assert.equal(requests.length,13);
  respond(12,resetView);await tick();
  element('reset-close').click();
  for (const [i, end, text] of [[13, null, /No expiry reported/], [14, expiry(-1), /Expired/], [15, expiry(0.5), /less than 1 minute left/]]) {
    reset().click();respond(i,{code:'ready',available_count:1,ticket:'fresh-token',credits:[{status:'available',expires_at:end,use_next:true}]});await tick();
    assert.match(creditRows()[0].textContent,text);
    element('reset-close').click();
  }
  reset().click();respond(16,{code:'no_eligible_credit',available_count:0,credits:[{status:'redeemed',expires_at:past}]});await tick();
  assert.match(element('reset-message').textContent,/0 reset credits left/);
  assert.match(creditRows()[0].textContent,/Used/);
  assert.equal(element('reset-confirm').hidden,true);
  element('reset-close').click();
  reset().click();respond(17,{code:'no_eligible_credit',available_count:0,credits:[]});await tick();
  assert.equal(element('reset-credit-details').hidden,true);
  assert.equal(creditRows().length,0);
  element('reset-close').click();
  console.log('PASS monitor: quota, routing recovery, warmup, guide, timing, theme, logout and reset credits');

  const notice = element('priority-notice'), resume = element('priority-clear');
  const detail = element('priority-detail'), message = element('priority-message');
  const pin = id => card(id)?.querySelector('.priority-pin');
  const latest = () => requests.at(-1);
  const reply = async (result, status=200) => {
    latest().resolve({ok:status===200, status, json:async()=>result});
    await tick();
  };
  const priorityView = {...resetView, accounts:resetView.accounts.map((a,i)=>({...a,priority_key:i!==2?'key-'+a.auth_index:undefined})),
    history:{...snapshot.history,decisions:[{model:'demo', at:after(-2), decision:{auth_id:'empty.json',reason:'manual_priority',candidates:[{auth_id:'empty.json'}]}}]}};
  element('refresh').click();await reply(priorityView);
  assert.equal(notice.hidden,true);
  assert.equal(list.findAll('.priority-pin').length,0,'unsupported monitor has no pins');
  const across = {...priorityView,routing_mode:'earliest_reset',selection_policy:'earliest_reset',
    accounts:priorityView.accounts.map((a,i)=>({...a,priority:[20,0,10][i]})),
    history:{...snapshot.history,decisions:['earliest_reset','usable_unknown_reset','quota_unknown_delegate'].map((reason,i)=>({
      model:'demo',at:after(-i),decision:{reason,auth_id:i===2?'':'empty.json',candidates:[{auth_id:'empty.json'}]},
    }))}};
  element('refresh').click();await reply(across);
  assert.equal(element('routing-mode').textContent,'Earliest reset');
  assert.equal(element('long-window').textContent,'Weekly left');
  assert.doesNotMatch(element('health').textContent,/Weekly reset priority/);
  assert.deepEqual(list.findAll('h2').map(title=>title.textContent),['Tier 1','Tier 2','Tier 3']);
  assert.deepEqual(cardIds(),['first.json','unknown.json','empty.json'],'tier order stays independent of the selected account');
  assert.match(card('empty.json').textContent,/Selected/);
  assert.doesNotMatch(list.textContent,/priority/i);
  assert.ok(list.findAll('h2').every(h=>h.className!=='sr-only'));
  assert.match(activity.textContent,/Earliest five-hour reset across all tiers/);
  assert.match(activity.textContent,/Usable quota; reset time unknown/);
  assert.match(activity.textContent,/CPA decided.*Quota unknown; delegated to CPA/);
  assert.doesNotMatch(activity.textContent,/highest usable tier|quota_unknown_delegate/);
  element('refresh').click();await reply({...across,selection_policy:'near_weekly_reset_then_earliest_reset',weekly_reset_priority_hours:1});
  assert.equal(element('routing-mode').textContent,'Earliest reset · Weekly priority 1h');
  element('search').value='empty';filters[1].click();
  assert.deepEqual(list.findAll('h2').map(h=>h.textContent),['Tier 3'],'search and filters preserve tier numbers');
  element('search').value='';filters[0].click();
  const automatic = {...priorityView,routing_mode:'tier_priority',manual_priority:{revision:'one'}};
  element('refresh').click();await reply(automatic);
  assert.equal(element('routing-mode').textContent,'Tier priority');
  assert.doesNotMatch(element('health').textContent,/Weekly reset priority/);
  assert.equal(notice.hidden,true,'automatic mode has no notice');
  assert.equal(list.findAll('.priority-pin').length,2);
  assert.equal(pin('unknown.json'),undefined);
  const first = pin('first.json');
  assert.equal(first.type,'button');
  assert.match(first.getAttribute('aria-label'), /Manual priority.*first.json.*router-wide/);
  assert.equal(first.getAttribute('aria-pressed'),'false');
  assert.ok(reset(),'reset controls remain separate');
  element('refresh').click();const oldPoll = latest();
  document.activeElement = first;
  first.click();
  assert.equal(oldPoll.options.signal.aborted,true);
  const post = latest();
  assert.equal(post.url,'/v0/management/plugins/quota-first-router/manual-priority');
  assert.equal(post.options.method,'POST');
  assert.equal(post.options.headers.Authorization,'Bearer secret');
  assert.equal(post.options.headers['Content-Type'],'application/json');
  assert.equal(post.options.redirect,'error');
  assert.equal(post.options.credentials,'same-origin');
  assert.deepEqual(JSON.parse(post.options.body),{action:'set',auth_index:'first',revision:'one',priority_key:'key-first'});
  assert.equal(pin('empty.json').getAttribute('aria-disabled'),'true');
  first.click();pin('empty.json').click();element('refresh').click();
  assert.equal(latest(),post,'save blocks competing writes and polls');
  await reply({ok:true});
  const reread = latest();
  assert.match(reread.url,/\/monitor$/);
  first.click();assert.equal(latest(),reread,'wait for a new revision');
  const active = {...priorityView,manual_priority:{revision:'two',auth_index:'first'}};
  await reply(active);
  oldPoll.resolve({ok:true,status:200,json:async()=>automatic});await tick();
  first.click();assert.equal(latest(),reread,'detached buttons cannot write with stale evidence');
  pin('first.json').handlers.click({detail:2});
  assert.equal(latest(),reread,'a fast save cannot turn the second click into a clear');
  assert.equal(pin('first.json').focused,true,'refresh preserves keyboard focus');
  document.activeElement = null;
  assert.equal(notice.hidden,false);
  assert.equal(element('priority-name').textContent,'first.json');
  assert.match(detail.textContent,/Router-wide.*Waiting for timer to start.*5h quota ends/);
  assert.equal(pin('first.json').getAttribute('aria-pressed'),'true');
  assert.doesNotMatch(card('first.json').textContent,/Manual priority/);
  assert.doesNotMatch(card('first.json').textContent,/Selected/);
  assert.match(card('empty.json').textContent,/Selected/);
  assert.match(activity.textContent,/Manual priority/);
  pin('empty.json').click();
  assert.deepEqual(JSON.parse(latest().options.body),{action:'set',auth_index:'empty',revision:'two',priority_key:'key-empty'});
  await reply({ok:true});
  const paused = {...priorityView,manual_priority:{revision:'three',auth_index:'empty',until:after(19),paused:true},
    accounts:priorityView.accounts.map(a=>a.auth_index==='empty' ? {...a,priority_key:undefined,availability:'exhausted'} : a)};
  await reply(paused);
  assert.equal(card('empty.json').dataset.exhausted,'true');
  assert.ok(card('empty.json').querySelector('.quota-alert'));
  assert.equal(pin('empty.json').getAttribute('aria-pressed'),'true');
  assert.match(card('empty.json').textContent,/Selected/);
  assert.match(detail.textContent,/Temporarily falling back.*Until 5h quota ends/);
  assert.ok(detail.textContent.includes(new Date(after(19)).toLocaleString()));
  filters[1].click();
  assert.equal(card('empty.json'),undefined);
  assert.equal(element('priority-name').textContent,'empty.json');
  assert.equal(notice.hidden,false);
  resume.click();
  assert.deepEqual(JSON.parse(latest().options.body),{action:'clear',revision:'three'});
  await reply({code:'stale_priority',message:'secret'},409);
  assert.match(latest().url,/\/monitor$/);
  await reply(active);
  assert.match(message.textContent,/Manual priority changed/);
  assert.doesNotMatch(message.textContent,/secret/);
  assert.equal(element('priority-name').textContent,'first.json');
  pin('first.json').click();
  assert.deepEqual(JSON.parse(latest().options.body),{action:'clear',revision:'two'});
  await reply({ok:true});await reply(automatic);
  assert.equal(notice.hidden,true);
  assert.equal(element('priority-name').textContent,'');
  for (const [code, pattern] of [['not_eligible',/Account or quota changed/],['invalid_request',/Refresh/],['priority_unavailable',/unavailable/]]) {
    pin('first.json').click();await reply({code},400);await reply(automatic);
    assert.match(message.textContent,pattern);
  }
  pin('first.json').click();await reply({},403);
  assert.equal(element('private').hidden,true);
  assert.equal(message.textContent,'');
  submit('secret');await reply(active);
  resume.click();const logoutWrite = latest();element('signout').click();
  await reply({ok:true});
  assert.equal(latest(),logoutWrite,'late POST response does not restart polling');
  assert.equal(element('routing-mode').textContent,'');
  assert.equal(element('routing-mode').hidden,true);
  assert.equal(element('priority-name').textContent,'');
  assert.equal(detail.textContent,'');
  assert.equal(writes,0);
  console.log('PASS monitor: routing modes, weekly override, manual priority eligibility, set, replace, pause, clear, history, stale data, errors and logout');
}

async function routingOrder() {
  const origin = 'https://fixture.test', consolePath = '/console/api/v1';
  const ids = new Map(), element = id => { if (!ids.has(id)) ids.set(id,new Element()); return ids.get(id); };
  const document = {hidden:false, documentElement:new Element(), createElement:tag=>new Element(tag), getElementById:element, addEventListener(){}};
  const accounts = [
    {id:'bravo.json', auth_index:'bravo', priority:20}, {id:'alpha-old-id', auth_index:'alpha', priority:20},
    {id:'delta.json', priority:10}, {id:'charlie.json', priority:10}, {id:'echo.json', priority:10},
  ];
  const board = {members:[{kind:'provider', priority:30}, ...accounts.map(a => {
    const name = a.id === 'alpha-old-id' ? 'alpha.json' : a.id;
    return {kind:'credential', id:name, name, key:'credential:'+name, priority:a.priority, weights:[{auth_index:a.auth_index}]};
  })]};
  const preferences = {preferences:{routing_card_order:{'credential:bravo.json':'1','credential:alpha.json':'2','credential:delta.json':'3'}}};
  const control = {snapshot:0, offline:false};
  const reads = [];
  const snapshot = () => ({server_time:'2026-01-01T00:00:00Z', state:'healthy', routing_mode:control.mode, accounts, history:{epoch:'one', incidents:[], decisions:[{
    model:control.snapshot ? 'other-model' : 'first-model',
    decision:{auth_id:accounts[control.snapshot].id, candidates:[{
      auth_id:accounts[control.snapshot].id, priority:99, five_hour_reset:control.snapshot ? '2026-01-01T00:01:00Z' : '2026-01-01T04:00:00Z',
    }]},
  }]} });
  const context = {document, URL, AbortController, AbortSignal, location:{origin, pathname:consolePath+'/plugin-host/v0/resource/plugins/quota-first-router/monitor'},
    setTimeout:()=>1, clearTimeout(){}, localStorage:{getItem:()=>null}, matchMedia:()=>({addEventListener(){}}),
    async fetch(url,options) {
      const path = new URL(url,origin).pathname;
      reads.push(path);
      if (path.endsWith('/monitor')) return {ok:true,json:async()=>snapshot()};
      assert.equal(new URL(url).origin,origin);
      assert.equal(options.headers,undefined,'the CPA management key must not be sent to Oh My CPA');
      assert.equal(options.credentials,'same-origin');
      return {ok:!control.offline, status:control.offline?503:200, json:async()=>path.endsWith('/preferences')?preferences:board};
    },
  };
  context.window=context; context.parent=context;
  vm.runInNewContext(fs.readFileSync(require('node:path').join(__dirname,'../web/monitor.js'),'utf8'),context);
  element('key').value='fixture-key';element('login').handlers.submit({preventDefault(){}});
  const tick=()=>new Promise(resolve=>setImmediate(resolve));
  await tick();
  const list=element('accounts'), order=()=>list.findAll('article').map(card=>card.dataset.accountId);
  const selected=()=>list.findAll('article').filter(card=>card.dataset.selected).map(card=>card.dataset.accountId);
  assert.deepEqual(reads.slice(1),[consolePath+'/management/routing',consolePath+'/preferences']);
  assert.deepEqual(list.findAll('h2').map(heading=>heading.textContent),['Tier 2 (Priority 20)','Tier 3 (Priority 10)'],'full Routing board determines tier numbering');
  const expected=['bravo.json','alpha-old-id','delta.json','charlie.json','echo.json'];
  assert.deepEqual(order(),expected,'saved cards first, followed by unranked accounts alphabetically');
  assert.deepEqual(selected(),['bravo.json']);
  assert.equal(list.findAll('.badge')[0].textContent,'Selected');
  control.snapshot=1; control.offline=true;
  element('refresh').click();await tick();
  assert.deepEqual(order(),expected,'a new pick, changed reset and console outage must not reorder cards');
  assert.deepEqual(selected(),['alpha-old-id']);
  control.offline=false;
  control.mode='earliest_reset';
  preferences.preferences.routing_card_order['credential:alpha.json']='0';
  element('refresh').click();await tick();
  assert.deepEqual(order(),['alpha-old-id','bravo.json','delta.json','charlie.json','echo.json'],'refresh reads changes saved on the Routing page');
  assert.deepEqual(list.findAll('h2').map(h=>h.textContent),['Tier 2','Tier 3'],'both modes follow the saved board');
  console.log('PASS monitor: saved Routing order in both modes, stable tier numbers and Selected badge, and offline fallback');
}

main().then(routingOrder).catch(error=>{console.error(error);process.exitCode=1;});
