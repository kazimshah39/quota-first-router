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
  assert.match(guide, /<form method="dialog"><button type="submit" autofocus>Close/);
  assert.match(guide, /id="help-content"[^>]*tabindex="0"[^>]*role="region"[^>]*aria-label=/);
  assert.ok(guide.includes('Only <strong>Use 1 reset credit</strong> spends a credit'));
  const docs = fs.readFileSync(require('node:path').join(__dirname,'../docs/monitor.md'),'utf8');
  for (const source of [docs]) {
    assert.match(source, /Early refill detected[\s\S]*Two fresh readings[\s\S]*deadline change alone is not enough[\s\S]*94% used → 0% used/);
    assert.match(source, /not the provider’s refill time[\s\S]*not proof of a provider-wide refill[\s\S]*only adds a history entry; it does not change routing/);
  }
  for (const source of [guide, docs]) {
    assert.match(source, /Smart Routing/);
    assert.match(source, /Earliest Reset/);
    assert.match(source, /routing_strategy/);
    assert.match(source, /demand[\s\S]*?nearest confirmed[\s\S]*?five-hour or weekly/i);
    assert.match(source, /intervals with no reported CPA work.*five-minute steps.*60–120 minutes/);
    if (source === docs) {
      assert.match(source, /healthy pick from the last 10 minutes.*session ID and caller scope.*by model/);
      assert.match(source, /within a quarter.*capped at 15 minutes.*first deadline is in 5 minutes or less/);
      assert.match(source, /keep A if B resets in 55 minutes, but switch to B if it resets in 10 minutes/);
    }
    assert.match(source, /upstream 502, 503 or 504.*for that model for 60 seconds.*not a block.*never eligibility/);
    assert.match(source, /known to be excluded\. Unknown quota never ends the round/);
    assert.match(source, /still-fresh Free or exhausted restrictions.*saved reading does not make an account eligible/);
    if (source === docs) {
      assert.match(source, /65,536 events.*4,096 events/);
      assert.match(source, /last quota sample.*used window expire.*does not measure wasted quota/);
    }
    assert.match(source, /61 minutes.*75 minutes.*5 minutes instead/);
    assert.match(source, /At pick.*Alternative.*Routing activity/);
    assert.match(source, /Reset in.*Est\. empty in.*No reliable estimate.*does not mean no one used/);
    assert.match(source, /Faster quota drop in a close call/);
    assert.match(source, /Reset confirmed · Checking quota….*four more times.*spend no credits/);
    assert.match(source, /Learning[\s\S]*Quiet[\s\S]*Estimate unavailable/);
    assert.match(source, /Observed.*prove use outside CPA.*percentage points per hour/);
    assert.doesNotMatch(source, /CPA records/);
    if (source === docs) for (const label of ['Forecast favors this account','Reset fallback','Room for pending requests','Kept the current account']) assert.ok(source.includes(label));
    assert.match(source, /matching CPA build.*loopback.*warmup_cpa_url.*warmup_state_dir/);
    assert.match(source, /Manual priority[\s\S]*router-wide[\s\S]*Resume automatic/);
    assert.match(source, /pinned by the caller/);
    assert.match(source, /5h quota left[\s\S]*Weekly left[\s\S]*Below each bar,[^\n]*Resets in 22m/);
    assert.match(source, /Waiting for timer to start/);
    assert.match(source, /Temporarily falling back/);
    assert.match(source, /unsupported model[\s\S]*without clearing the preference/);
    if (source === docs) assert.match(source, /warmup_state_dir.*warmup can be off/);
    assert.match(source, /not proof of which account served the request/);
    assert.match(source, /no test prompt and spends no reset credit/);
    assert.match(source, /When quota is exhausted, the warning icon and reset time replace routine routing and warmup waits/);
    assert.match(source, /Routing · On hold until/);
    assert.match(source, /Quota checks continue.*Free exclusion ends automatically/);
    assert.match(source, /only if normal routing selects it/);
    assert.match(source, /two fresh checks show no use/);
    if (source === docs) assert.match(source, /up to 3 seconds total/);
    assert.match(source, /A weekly reset alone does not trigger warmup/);
     assert.match(source, /Warmup queued · starting soon.*Warmup waiting · confirming the timer is idle.*Warmup already tried for this idle period/);
     assert.match(source, /Timer not started · waits for weekly reset/);
    assert.match(source, /Weekly exhaustion waits for the weekly reset and a fresh check/);
    assert.match(source, /failed quota read cannot confirm warmup/);
    if (source === docs) {
      assert.match(source, /After three failed checks in a row, .*Warmup delayed · Check CPA access and account status/);
      assert.match(source, /retry once, 10–20 minutes later/);
    }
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
  const snapshot={routing_mode:'smart',selection_policy:'smart',server_time:new Date().toISOString(),mode:'active',state:'healthy',accounts:[],total_accounts:0,fresh_accounts:0,picks:0,routed:0,poll_interval:'1m0s',history:{epoch:'one',started_at:new Date().toISOString(),decisions:[],incidents:[],decision_evictions:0,incident_evictions:0,candidate_truncations:0}};
  requests[0].resolve({ok:true,status:200,json:async()=>snapshot});await tick();
  assert.equal(element('private').hidden,true,'late response must not restore logged-out diagnostics');
  assert.equal(element('activity-picks').textContent,'','logout clears pick metrics');
  assert.equal(element('history-note').textContent,'');
  const now=Date.parse(snapshot.server_time), after=minutes=>new Date(now+minutes*60000).toISOString();
  const quota = {plan_type:'plus',five_hour:{utilization:20,resets_at:after(19)},seven_day:{utilization:62,resets_at:after(2*1440+4*60)},model_windows:{'gpt-example':[{utilization:100,resets_at:after(-1)}]}};
  const populated = {...snapshot, total_accounts:4, fresh_accounts:3, history:{...snapshot.history, decisions:[{provider:'codex', model:'gpt-example', at:snapshot.server_time, sequence:1, decision:{auth_id:'primary', reason:'smart_reset', candidates:[{auth_id:'primary', priority:20, reason:'ready'}]}}]}, accounts:[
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
  assert.equal(element('routing-mode').textContent,'Smart Routing');
  assert.equal(element('health').textContent,'3/4 fresh');
  assert.match(element('activity').textContent,/Reset fallback/);
  assert.equal(list.findAll('.forecast').length,0,'no estimate invented for missing data');
  assert.doesNotMatch(cards()[2].textContent,/Quota usable|Last offered/);
  assert.match(list.textContent,/Timer not started/);
  assert.match(list.textContent,/Warmup waiting · this account is busy/);
  assert.doesNotMatch(cards()[3].textContent,/Warmup skipped · account identity unclear/);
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
  const metrics = () => element('activity-picks').textContent;
  assert.match(metrics(), /Codex · 1 pick · 0 same-model switches · 0 account and model changes/);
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
    {...current, id:'trial', routing_status:'trial_ready', five_hour_idle:true},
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
    {...current, id:'queued', five_hour_idle:true, warmup_status:'pending'},
    {...current, id:'persistent-check', five_hour_idle:true, warmup_status:'cpa_unavailable'},
    {...current, id:'idle-check', five_hour_idle:true, warmup_status:'awaiting_idle'},
    {...current,id:'stale-sent',availability:'stale',warmup_status:'sent'},
    {...current,id:'no-snapshot',quota:undefined,warmup_status:'checking'},
    {...current,id:'failed-sent',last_error:'quota_http_503',warmup_status:'sent'},
    {...current,id:'provider-login',last_error:'quota_http_401',warmup_status:'checking'},
    {...current,id:'weekly-idle',five_hour_idle:true,warmup_status:'quota_blocked',availability:'exhausted',quota:{...current.quota,seven_day:{utilization:100,resets_at:after(60)}}},
    {...current, id:'five-empty', availability:'exhausted', quota:{...current.quota, five_hour:{utilization:100,resets_at:after(40)}}, routing_status:'cooldown', routing_until:after(40)},
    {...current, id:'both-empty', availability:'exhausted', quota:{...current.quota, five_hour:{utilization:101,resets_at:after(40)}, seven_day:{utilization:100,resets_at:after(60)}}},
    ...['stale','reset_pending_refresh','unknown'].map(availability=>({...current,id:'edge-'+availability,availability,quota:{...current.quota,five_hour:{utilization:100,resets_at:after(40)},seven_day:{utilization:100,resets_at:after(60)}}})),
    {...current,id:'edge-failed',availability:'exhausted',last_error:'quota_http_503',quota:{...current.quota,five_hour:{utilization:100,resets_at:after(40)}}},
    {...current,id:'edge-elapsed',availability:'exhausted',quota:{...current.quota,five_hour:{utilization:100,resets_at:after(-1)},seven_day:{utilization:100,resets_at:after(-1)}}},
    {...current,id:'edge-monthly',availability:'exhausted',quota:{five_hour_absent:true,seven_day:{utilization:100,resets_at:after(60)}}},
    {...current,id:'edge-free',availability:'exhausted',free_plan_excluded:true,quota:{...current.quota,five_hour:{utilization:100,resets_at:after(40)}}},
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
  assert.match(card('attempted').textContent,/Warmup already tried for this idle period/);
  assert.match(card('queued').textContent,/Warmup queued · starting soon/);
  assert.match(card('busy').textContent,/Routing · Checking recovery.*Warmup waiting · this account is busy/);
  assert.match(card('idle-check').textContent,/Warmup waiting · confirming the timer is idle/);
  assert.doesNotMatch(card('idle-check').textContent,/Warmup delayed/);
  assert.match(card('weekly-idle').textContent,/Timer not started · waits for weekly reset/);
  assert.equal((card('weekly-idle').textContent.match(/Weekly quota exhausted/g)||[]).length,1);
  assert.doesNotMatch(card('idle-check').textContent,/waits for weekly reset/);
  for (const id of ['stale-sent','no-snapshot','failed-sent','provider-login','weekly-idle']) assert.doesNotMatch(card(id).textContent,/Warmup (sent|checking|waiting)/);
  assert.match(card('provider-login').textContent,/Quota check failed · Sign in to the provider again/);
  assert.match(card('weekly-idle').textContent,/Weekly quota exhausted · waiting for weekly reset and a fresh quota check/);
  assert.doesNotMatch(card('five-empty').textContent,/Weekly quota exhausted/);
  assert.match(card('persistent-check').textContent,/Warmup delayed · Check CPA access and account status/);
  assert.doesNotMatch(list.textContent,/Warmup waiting · router check/);
  assert.match(card('login-empty').textContent,/Sign-in required/);
  assert.doesNotMatch(list.textContent,/previous attempt before upgrade/);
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
  const attentionFilter = element('filter-attention');
  attentionFilter.click();
  const attention = cards().map(c=>c.dataset.accountId).sort();
  const wanted = recovery.accounts.filter(a=>a.last_error || ['sign_in','unavailable'].includes(a.routing_status)).map(a=>a.id).sort();
  assert.deepEqual(attention, wanted);
  for (const id of ['login','blocked','provider-login','login-empty']) assert.ok(attention.includes(id), id + ' needs attention');
  for (const id of ['cooling','checking','trial','five-empty','weekly-empty','unknown-code']) assert.ok(!attention.includes(id), id + ' is not a problem');
  for (const c of cards()) assert.match(c.textContent, /Sign-in required|Unavailable in CPA|Quota check failed/, 'every listed row says why');
  assert.equal(attentionFilter.getAttribute('aria-label'),'Needs attention (' + wanted.length + ')');
  assert.equal(attentionFilter.getAttribute('aria-pressed'),'true');
  const fiveFilter = element('filter-five-exhausted'), weeklyFilter = element('filter-weekly-exhausted');
  fiveFilter.click();
  assert.deepEqual(cardIds(), ['both-empty','five-empty']);
  assert.equal(fiveFilter.getAttribute('aria-label'),'5h exhausted (2)');
  assert.equal(fiveFilter.getAttribute('aria-pressed'),'true');
  weeklyFilter.click();
  assert.deepEqual(cardIds(), ['both-empty','exhausted-warmup','weekly-empty','weekly-idle']);
  assert.equal(weeklyFilter.getAttribute('aria-label'),'Weekly exhausted (4)');
  element('search').value='both'; element('search').handlers.input();
  assert.equal(fiveFilter.getAttribute('aria-label'),'5h exhausted (1)');
  assert.equal(weeklyFilter.getAttribute('aria-label'),'Weekly exhausted (1)');
  assert.deepEqual(cardIds(), ['both-empty']);
  element('search').value='edge'; element('search').handlers.input();
  assert.match(list.textContent,/No accounts match this search and filter/);
  assert.equal(weeklyFilter.getAttribute('aria-label'),'Weekly exhausted (0)');
  element('search').value=''; element('search').handlers.input();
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
  assert.deepEqual(list.findAll('h3').map(title=>title.textContent), ['alex+work@example.test','alex+work@example.test','codex-12345678-non-email.json','user-name@gmail.com']);
  assert.deepEqual(cardIds(),named.accounts.map(a=>a.id),'stable ID breaks ties between equal display names');
  assert.deepEqual(list.findAll('h2').map(h=>h.textContent),['Codex'],'a group with no logins is hidden');
  const exhaustedAccount = card(named.accounts[0].id);
  assert.match(exhaustedAccount.children[0].textContent,/Plus/);
  assert.match(card(named.accounts[3].id).children[0].textContent,/Free/);
  assert.ok(cards().every(card=>!card.textContent.includes('Priority')));
  assert.match(cards()[1].textContent,/Warmup couldn’t start timer · request refused/);
  assert.match(exhaustedAccount.textContent,/19m/,'confirmed warmup still shows the normal reset timer');
  assert.doesNotMatch(exhaustedAccount.textContent,/warmup/i,'confirmed warmup does not add a notice');
  assert.doesNotMatch(exhaustedAccount.textContent,/Other quota limit reached/);
  assert.match(exhaustedAccount.textContent,/gpt-example quota limit reached/);
  assert.equal(exhaustedAccount.dataset.exhausted,'true');
  assert.equal(exhaustedAccount.querySelector('.quota-alert').attributes['aria-label'],'Quota exhausted');
  assert.doesNotMatch(exhaustedAccount.textContent,/Quota exhausted/);
  const filters = ['all','available','exhausted','free'].map(name=>element('filter-'+name));
  assert.deepEqual(filters.map(el=>el.getAttribute('aria-label')), ['All (4)','Available (1)','Exhausted (1)','Free (1)']);
  assert.equal(fiveFilter.getAttribute('aria-label'),'5h exhausted (0)','model-only exhaustion is not a general 5h block');
  assert.equal(weeklyFilter.getAttribute('aria-label'),'Weekly exhausted (0)','model-only exhaustion is not a general weekly block');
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
  assert.deepEqual(list.findAll('h2').map(h=>h.textContent),['Codex'],'a group with no logins is hidden');
  filters[1].click();
  assert.deepEqual(cardIds(),[named.accounts[1].id]);
  element('search').value='gMaIL'; element('search').handlers.input();
  assert.deepEqual(filters.map(el=>el.getAttribute('aria-label')), ['All (1)','Available (0)','Exhausted (0)','Free (1)']);
  assert.match(list.textContent,/No accounts match this search and filter/);
  filters[3].click(); assert.match(list.textContent,/user-name@gmail.com/);
  element('search').value=''; element('search').handlers.input();
  filters[0].click(); assert.equal(cards().length,4);
  assert.equal(requests.length,savedRequests,'account filters must only read cached data');
  const metricPick = (provider, model, auth_id) => ({provider, model, at:snapshot.server_time, decision:{auth_id}});
  const noPicksView = {...named, history:{...named.history, decisions:[metricPick('codex','x','')]}};
  element('refresh').click();requests[4].resolve({ok:true,status:200,json:async()=>noPicksView});await tick();
  assert.match(metrics(), /Codex · 0 picks · 0 same-model switches · 0 account and model changes/);
  requests.splice(4,1);
  const metricView = {...named, history:{...named.history, decisions:[
    metricPick('codex','x','b'), metricPick('claude','x','c'), metricPick('codex','y','a'),
    metricPick('codex','x',''), metricPick('codex','x','a'), metricPick('claude','x','d'),
  ]}};
  element('refresh').click();requests[4].resolve({ok:true,status:200,json:async()=>metricView});await tick();
  assert.match(metrics(), /Codex · 3 picks · 1 same-model switch · 1 account and model change/);
  assert.match(metrics(), /Claude · 2 picks · 1 same-model switch · 0 account and model changes/);
  element('model').value='y';element('model').handlers.change();
  assert.match(metrics(), /Codex · 3 picks · 1 same-model switch · 1 account and model change/);
  element('model').value='';element('model').handlers.change();
  requests.splice(4,1);
  const history={...named.history,decisions:[...named.history.decisions,...Array.from({length:7},(_,i)=>({model:'another-model',sequence:i+2,at:after(i),decision:{reason:['smart_forecast','smart_reset','smart_capacity','smart_stable','smart_overload','smart_outside','smart_outside'][i]}}))],incidents:[{kind:'quota',code:'quota_http_503',at:after(-2),last_at:after(8),sequence:1,account:named.accounts[0].id}]};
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

  const notice = element('priority-notice-codex'), resume = element('priority-clear-codex');
  const detail = element('priority-detail-codex'), message = element('priority-message');
  const pin = id => card(id)?.querySelector('.priority-pin');
  const latest = () => requests.at(-1);
  const reply = async (result, status=200) => {
    latest().resolve({ok:status===200, status, json:async()=>result});
    await tick();
  };
  reset().click();await reply({code:'ready',available_count:1,ticket:'delayed-reset'});
  element('reset-confirm').click();await reply({code:'reset',confirmed_at:after(-0.5)});
  const postCount = requests.filter(r => r.options.method === 'POST').length;
  const waiting = {...resetView.accounts[0],availability:'exhausted',reset_checking:true,can_check_resets:false};
  await reply({...resetView,accounts:[waiting]});
  assert.match(element('reset-message').textContent,/Reset confirmed · Checking quota/);
  assert.match(list.textContent,/Reset confirmed · Checking quota/);
  assert.equal(list.findAll('button').length,0,'no second reset while waiting');
  element('filter-exhausted').click();assert.equal(cards().length,1);
  element('refresh').click();await reply({...resetView,accounts:[{...resetView.accounts[0],quota:{...quota,read_at:after(-0.1)}}]});
  assert.match(element('reset-message').textContent,/Quota is available again/);
  assert.equal(cards().length,0,'account leaves Exhausted only on updated quota');
  element('reset-close').click();element('filter-all').click();
  assert.equal(requests.filter(r => r.options.method === 'POST').length,postCount);
  const priorityView = {...resetView, accounts:resetView.accounts.map((a,i)=>({...a,priority_key:i!==2?'key-'+a.auth_index:undefined})),
    history:{...snapshot.history,decisions:[{model:'demo', at:after(-2), decision:{auth_id:'empty.json',reason:'manual_priority',candidates:[{auth_id:'empty.json'}]}}]}};
  element('refresh').click();await reply(priorityView);
  assert.equal(notice.hidden,true);
  assert.equal(list.findAll('.priority-pin').length,0,'unsupported monitor has no pins');
  const smart = {...priorityView, usage:{completed:12,failed:2,input_tokens:900,cached_tokens:300,output_tokens:80},
    manual_priority:{codex:{revision:'one'}},
    accounts:priorityView.accounts.map((a,i)=>({...a,priority:[20,0,10][i],smart:[
      {status:'observed',window:'5h',rate:4,confidence:'medium',exhaustion_at:after(40),reserved:2},
      {status:'learning'}, {status:'quiet'},
    ][i]})),
    history:{...snapshot.history,decisions:['smart_forecast','smart_reset','smart_capacity','smart_stable','quota_unknown_delegate','no_usable_quota','smart_overload'].map((reason,i)=>({
      model:'demo',at:after(-i),decision:{reason,auth_id:i===4 || i===5 ? '' : 'empty.json',candidates:[]},
    }))}};
  element('refresh').click();await reply(smart);
  assert.equal(element('routing-mode').textContent,'Smart Routing');
  assert.equal(element('long-window').textContent,'Weekly left');
  assert.deepEqual(list.findAll('h2').map(h=>h.textContent),['Codex'],'a group with no logins is hidden');
  assert.deepEqual(cardIds(),['empty.json','first.json','unknown.json'],'account names, not priority or estimates, determine order');
  assert.match(card('empty.json').textContent,/Selected/);
  const estimate = id => element('activity-picks').findAll('.forecast').find(n=>n.textContent.startsWith('Estimate · ' + id + ' · '))?.textContent.split(' · ').slice(2).join(' · ');
  assert.equal(list.findAll('.forecast').length,0, 'estimates stay in Routing activity');
  const estimateDetails = element('activity-picks').querySelector('details');
  assert.equal(estimateDetails.open, false, 'estimates start collapsed');
  assert.equal(estimateDetails.querySelector('summary').textContent, 'Codex estimates');
  assert.equal(estimate('empty.json'),'Learning');
  assert.equal(estimate('unknown.json'),'Quiet · No quota use observed');
  assert.equal(estimate('first.json'),'Observed · 5h: 4 pts/hour · Est. empty at ' + retryTime + ' · medium confidence · 2 reserved');
  assert.ok(reset() && pin('first.json'),'actions remain separate from estimates');
  assert.equal(ids.has('usage'),false,'dashboard does not render CPA totals from the monitor response');
  assert.match(activity.textContent,/Forecast favors this account.*Reset fallback.*Room for pending requests.*Kept the current account/);
  assert.match(activity.textContent,/CPA decided.*Quota unknown; delegated to CPA/);
  assert.match(activity.children[5].textContent,/No pick.*No observed usable quota/);
  assert.doesNotMatch(activity.children[5].textContent,/CPA decided/);
  element('activity-more').click();
  assert.match(activity.textContent,/Preferred another account after a recent upstream error/);
  element('activity-more').click();
  assert.doesNotMatch(activity.textContent,/smart_|quota_unknown_delegate/);
  const beforeFilters = latest();
  element('search').value='empty';filters[1].click();
  assert.deepEqual(cardIds(),['empty.json']);
  assert.equal(latest(),beforeFilters);
  element('search').value='';filters[0].click();
  element('refresh').click();await reply({...smart, usage:{completed:0}, accounts:smart.accounts.map((a,i)=>({...a,smart:[
    {status:'unavailable',rate:4,window:'5h'}, {status:'observed',window:'weekly',rate:0.005,exhaustion_at:after(-1)},
    {status:'observed',window:'<not a window>',confidence:'<unknown>',rate:100,exhaustion_at:'invalid',reserved:-1},
  ][i]}))});
  assert.equal(estimate('first.json'),'Estimate unavailable');
  assert.equal(estimate('empty.json'),'Observed · Weekly: ' + (0.005).toLocaleString() + ' pts/hour');
  assert.equal(estimate('unknown.json'),'Observed','bad or absent fields do not become estimates');
  assert.match(card('empty.json').textContent,/Selected/,'selection survives missing candidate details');
  const comparison = {
    basis:'outside', horizon_minutes:90,
    selected:{auth_id:'empty.json',five_left:65,weekly_left:23,reset_at:after(141),exhaustion_at:after(-25),rate:52.2,window:'5h',confidence:'high'},
    alternative:{auth_id:'first.json',five_left:93,weekly_left:56,reset_at:after(-39)},
  };
  const pick = (basis, reason, change={}, model='demo') => ({model, at:after(-100), decision:{
    auth_id:change.selected?.auth_id || 'empty.json', reason, comparison:{...comparison, basis, ...change},
  }});
  const picks = [
    pick('outside','smart_outside'),
    pick('outside','smart_outside',{alternative:{...comparison.alternative,weekly_left:50}}),
    {...pick('deadline','smart_forecast'), switch_cause:'capacity'},
    pick('deadline','smart_reset',{selected:comparison.alternative,alternative:comparison.selected}),
    pick('gain','smart_forecast'),
    pick('capacity','smart_capacity',{alternative:{auth_id:'former.json',weekly_left:0.02,tight:true}}),
    pick('stable','smart_stable'), pick('overload','smart_overload'), pick('tie','smart_reset'), pick('manual','manual_priority'),
    pick('pin','smart_reset',{alternative:null,horizon_minutes:undefined}),
    pick('only','smart_reset',{alternative:null,horizon_minutes:undefined,selected:{auth_id:'empty.json',weekly_left:42}},'other'),
  ];
  const recorded = {...smart, history:{...smart.history,decisions:picks}};
  element('refresh').click();await reply(recorded);
  const atPick = () => activity.firstChild.querySelector('.pick-comparison');
  const saved = atPick().textContent;
  assert.equal(list.findAll('.pick-comparison').length,0);
  assert.equal(activity.firstChild.querySelector('.pick-comparison').textContent,saved);
  assert.match(saved,/At pick · Faster quota drop in a close call · 90 min simulation/);
  assert.deepEqual(atPick().findAll('dt').map(n=>n.textContent),['Selected','Alternative']);
  assert.match(saved,/5h 65% left · Weekly 23% left · Reset in 241 min · Est. empty in 75 min/);
  assert.ok(saved.includes('5h: ' + (52.2).toLocaleString() + ' pts/hour · high confidence'));
  assert.match(saved,/first.json · 5h 93% left · Weekly 56% left · Reset in 61 min · No reliable estimate/);
  assert.doesNotMatch(saved,/4 pts\/hour|40 min|smart_|Invalid Date|NaN/);
  assert.match(activity.children[1].textContent,/Weekly 50% left/,'different comparisons never collapse into one');
  assert.match(activity.textContent,/Switched: more room for pending work.*Estimated to run out sooner.*Nearest known reset.*Expected to fit more requests/);
  assert.match(activity.children[2].textContent,/Switched: more room for pending work.*At pick · Estimated to run out sooner.*first.json/);
  assert.match(activity.textContent,/Room for pending requests.*former.json · Weekly <0.1% left · No reliable estimate · Little room after pending work/);
  element('activity-more').click();
  assert.match(activity.textContent,/Kept the current account.*At pick · Preferred another account after a recent upstream error.*Account ID broke the tie.*Manual priority.*Pinned by the caller.*Only eligible account/);
  element('activity-more').click();
  element('refresh').click();await reply({...recorded, routing_mode:'earliest_reset'});
  assert.equal(element('routing-mode').textContent,'Earliest Reset');
  assert.equal(element('activity-picks').findAll('.forecast').length,0);
  assert.doesNotMatch(element('activity-picks').textContent,/Codex estimates/);
  assert.match(atPick().textContent,/5h 65% left · Weekly 23% left · Reset in 241 min/);
  assert.doesNotMatch(atPick().textContent,/Est\. empty|pts\/hour|confidence|simulation|No reliable estimate/);
  assert.match(atPick().textContent,/Faster quota drop in a close call/,'historical reason remains');
  element('refresh').click();await reply(recorded);
  const lastRead = latest();
  element('search').value='empty';element('search').handlers.input();
  assert.deepEqual(cardIds(),['empty.json']);
  assert.equal(atPick().textContent,saved,'search cannot change the alternative');
  filters[2].click();assert.equal(list.findAll('.pick-comparison').length,0);
  assert.equal(activity.firstChild.querySelector('.pick-comparison').textContent,saved);
  filters[0].click();element('search').value='';
  const model = element('model');
  model.value='other';model.handlers.change();
  assert.match(atPick().textContent,/Only eligible account.*Weekly 42% left/);
  assert.doesNotMatch(atPick().textContent,/Alternative|simulation|5h|Reset in|Est. empty/);
  assert.equal(activity.children.length,1);
  model.value='';model.handlers.change();
  assert.equal(latest(),lastRead,'comparisons, filtering and expansion only use saved history');
  element('refresh').click();await reply({...recorded,server_time:after(200),accounts:recorded.accounts.map(a=>({...a,quota:{},smart:null}))});
  assert.equal(atPick().textContent,saved,'neither new quota nor elapsed time changes an earlier pick');
  console.log('PASS monitor: at-pick comparisons, reasons, model and account filters');
  const automatic = {...priorityView,manual_priority:{codex:{revision:'one'}}};
  element('refresh').click();await reply(automatic);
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
  assert.deepEqual(JSON.parse(post.options.body),{provider:'codex',action:'set',auth_index:'first',revision:'one',priority_key:'key-first'});
  assert.equal(pin('empty.json').getAttribute('aria-disabled'),'true');
  first.click();pin('empty.json').click();element('refresh').click();
  assert.equal(latest(),post,'save blocks competing writes and polls');
  await reply({ok:true});
  const reread = latest();
  assert.match(reread.url,/\/monitor$/);
  first.click();assert.equal(latest(),reread,'wait for a new revision');
  const active = {...priorityView,manual_priority:{codex:{revision:'two',auth_index:'first'}}};
  await reply(active);
  oldPoll.resolve({ok:true,status:200,json:async()=>automatic});await tick();
  first.click();assert.equal(latest(),reread,'detached buttons cannot write with stale evidence');
  pin('first.json').handlers.click({detail:2});
  assert.equal(latest(),reread,'a fast save cannot turn the second click into a clear');
  assert.equal(pin('first.json').focused,true,'refresh preserves keyboard focus');
  document.activeElement = null;
  assert.equal(notice.hidden,false);
  assert.equal(element('priority-name-codex').textContent,'first.json');
  assert.match(detail.textContent,/Router-wide.*Waiting for timer to start.*5h quota ends/);
  assert.equal(pin('first.json').getAttribute('aria-pressed'),'true');
  assert.doesNotMatch(card('first.json').textContent,/Manual priority/);
  assert.doesNotMatch(card('first.json').textContent,/Selected/);
  assert.match(card('empty.json').textContent,/Selected/);
  assert.match(activity.textContent,/Manual priority/);
  pin('empty.json').click();
  assert.deepEqual(JSON.parse(latest().options.body),{provider:'codex',action:'set',auth_index:'empty',revision:'two',priority_key:'key-empty'});
  await reply({ok:true});
  const paused = {...priorityView,manual_priority:{codex:{revision:'three',auth_index:'empty',until:after(19),paused:true}},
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
  assert.equal(element('priority-name-codex').textContent,'empty.json');
  assert.equal(notice.hidden,false);
  resume.click();
  assert.deepEqual(JSON.parse(latest().options.body),{provider:'codex',action:'clear',revision:'three'});
  await reply({code:'stale_priority',message:'secret'},409);
  assert.match(latest().url,/\/monitor$/);
  await reply(active);
  assert.match(message.textContent,/Manual priority changed/);
  assert.doesNotMatch(message.textContent,/secret/);
  assert.equal(element('priority-name-codex').textContent,'first.json');
  pin('first.json').click();
  assert.deepEqual(JSON.parse(latest().options.body),{provider:'codex',action:'clear',revision:'two'});
  await reply({ok:true});await reply(automatic);
  assert.equal(notice.hidden,true);
  assert.equal(element('priority-name-codex').textContent,'');
  for (const [code, pattern] of [['not_eligible',/Account or quota changed/],['invalid_request',/Refresh/],['priority_unavailable',/unavailable/]]) {
    pin('first.json').click();await reply({code},400);await reply(automatic);
    assert.match(message.textContent,pattern);
  }
  pin('first.json').click();await reply({},403);
  assert.equal(element('private').hidden,true);
  assert.equal(message.textContent,'');
  submit('secret');await reply({...active,usage:smart.usage,accounts:active.accounts.map(a=>({...a,smart:{status:'learning'}}))});
  assert.ok(element('activity-picks').findAll('.forecast').length, 'estimates exist before logout');
  resume.click();const logoutWrite = latest();element('signout').click();
  assert.equal(element('activity-picks').textContent, '', 'logout clears all estimates');
  await reply({ok:true});
  assert.equal(latest(),logoutWrite,'late POST response does not restart polling');
  assert.equal(element('routing-mode').textContent,'');
  assert.equal(element('routing-mode').hidden,true);
  assert.equal(element('priority-name-codex').textContent,'');
  assert.equal(detail.textContent,'');
  assert.equal(writes,0);
  console.log('PASS monitor: Smart Routing, estimates, manual priority eligibility, set, replace, pause, clear, history, stale data, errors and logout');
}

async function routingOrder() {
  const origin = 'https://fixture.test', consolePath = '/console/api/v1';
  const ids = new Map(), element = id => { if (!ids.has(id)) ids.set(id,new Element()); return ids.get(id); };
  const document = {hidden:false, documentElement:new Element(), createElement:tag=>new Element(tag), getElementById:element, addEventListener(){}};
  const accounts = [
    {id:'bravo.json', auth_index:'bravo', priority:20}, {id:'alpha-old-id', auth_index:'alpha', priority:20},
    {id:'delta.json', priority:10}, {id:'charlie.json', priority:10}, {id:'echo.json', priority:10},
  ];
  let selectedIndex = 0;
  const reads = [];
  const snapshot = () => ({server_time:'2026-01-01T00:00:00Z', state:'healthy', routing_mode:'smart', accounts, history:{epoch:'one', incidents:[], decisions:[{
    model:selectedIndex ? 'other-model' : 'first-model',
    decision:{auth_id:accounts[selectedIndex].id, candidates:[{auth_id:accounts[selectedIndex].id}]},
  }]} });
  const context = {document, URL, AbortController, AbortSignal, location:{origin, pathname:consolePath+'/plugin-host/v0/resource/plugins/quota-first-router/monitor'},
    setTimeout:()=>1, clearTimeout(){}, localStorage:{getItem:()=>null}, matchMedia:()=>({addEventListener(){}}),
    async fetch(url,options) {
      const path = new URL(url,origin).pathname;
      reads.push(path);
      assert.equal(options.headers.Authorization,'Bearer fixture-key');
      return {ok:true,json:async()=>snapshot()};
    },
  };
  context.window=context; context.parent=context;
  vm.runInNewContext(fs.readFileSync(require('node:path').join(__dirname,'../web/monitor.js'),'utf8'),context);
  element('key').value='fixture-key';element('login').handlers.submit({preventDefault(){}});
  const tick=()=>new Promise(resolve=>setImmediate(resolve));
  await tick();
  const list=element('accounts'), order=()=>list.findAll('article').map(card=>card.dataset.accountId);
  const selected=()=>list.findAll('article').filter(card=>card.dataset.selected).map(card=>card.dataset.accountId);
  const expected=['alpha-old-id','bravo.json','charlie.json','delta.json','echo.json'];
  assert.deepEqual(order(),expected);
  assert.deepEqual(selected(),['bravo.json']);
  assert.equal(list.findAll('.badge')[0].textContent,'Selected');
  selectedIndex=1;
  accounts[1].smart={status:'learning'};
  accounts[1].priority=0;
  element('refresh').click();await tick();
  assert.deepEqual(order(),expected,'a new pick, estimate and priority must not reorder cards');
  assert.deepEqual(selected(),['alpha-old-id']);
  const path='/v0/management/plugins/quota-first-router/monitor';
  assert.deepEqual(reads,[path,path],'the hosted monitor does not read the Routing board or preferences');
  console.log('PASS monitor: stable account order, Selected badge and no extra host reads');
}

async function claudeRouting() {
  const ids = new Map(), element = id => { if (!ids.has(id)) ids.set(id,new Element()); return ids.get(id); };
  const document = {hidden:false,documentElement:new Element(),createElement:tag=>new Element(tag),createElementNS:(_,tag)=>new Element(tag),getElementById:element,addEventListener(){}};
  const requests = [];
  const context = {document, URL, AbortController, AbortSignal, location:{origin:'https://fixture.test'}, localStorage:{getItem:()=>null}, matchMedia:()=>({addEventListener(){}}),
    setTimeout:()=>1, clearTimeout(){},
    fetch(url,options){return new Promise(resolve=>requests.push({url,options,resolve}));},
  };
  context.window=context; context.parent=context;
  vm.runInNewContext(fs.readFileSync(require('node:path').join(__dirname,'../web/monitor.js'),'utf8'),context);
  const tick = () => new Promise(resolve=>setImmediate(resolve));
  const reply = async (body, status=200) => { requests.at(-1).resolve({ok:status===200,status,json:async()=>body}); await tick(); };
  const at = '2026-03-01T10:00:00Z', now = Date.parse(at), after = minutes => new Date(now+minutes*60000).toISOString();
  const window_ = (utilization, minutes) => ({utilization, ...(minutes ? {resets_at:after(minutes)} : {})});
  const claude = (id, extra={}) => ({id, provider:'claude', auth_index:'i-'+id, priority_key:'key-'+id, availability:'ready', next_refresh:after(5),
    quota:{provider:'claude', plan_type:'max', read_at:after(-1), five_hour:window_(20,60), seven_day:window_(40,3*1440), model_windows:{}}, ...extra});
  const codex = {id:'codex-zed@example.test.json', provider:'codex', auth_index:'i-zed', priority_key:'key-zed', availability:'ready', can_check_resets:true,
    quota:{plan_type:'plus', read_at:after(-1), five_hour:window_(10,30), seven_day:window_(50,1440), reset_credits_available:1, model_windows:{'gpt-5.4':[window_(100,60)]}}};
  const idle = claude('claude-idle@example.test.json', {five_hour_idle:true});
  idle.quota.five_hour = window_(0); idle.quota.plan_type = 'pro';
  const used = claude('claude-used@example.test.json', {availability:'exhausted', smart:{status:'learning'}, warmup_status:'pending', can_check_resets:true});
  used.quota.seven_day = window_(100,1440); used.quota.reset_credits_available = 3;
  const accounts = [codex, used, idle, claude('claude-bee.json', {email:'bee@googlemail.com', last_error:'quota_http_503'})];
  const evidence = (auth_id, days) => ({auth_id, five_left:80, weekly_left:60, reset_at:after(days*1440)});
  const claudeRecord = (model, auth_id, reason='claude_weekly_reset') => ({provider:'claude', model, at, sequence:1, decision:{auth_id, reason,
    ...(auth_id ? {comparison:{basis:reason, selected:evidence(auth_id,1), alternative:evidence(used.id,3)}} : {}), candidates:[]}});
  const decisions = [
    claudeRecord('claude-opus-4', idle.id),
    {provider:'codex', model:'gpt-5.4', at, sequence:2, decision:{auth_id:codex.id, reason:'smart_reset', candidates:[]}},
    claudeRecord('claude-sonnet-4', '', 'claude_all_exhausted'),
    claudeRecord('claude-sonnet-4', '', 'caller_pin'),
    claudeRecord('claude-haiku-4', idle.id, 'claude_only'),
  ];
  decisions.forEach((r,i) => { r.sequence = decisions.length - i; });
  const view = {server_time:at, state:'healthy', total_accounts:4, fresh_accounts:4, accounts,
    manual_priority:{claude:{revision:'c1'}, codex:{revision:'x1'}},
    history:{epoch:'one', incidents:[], decisions}};
  element('key').value='fixture-key'; element('login').handlers.submit({preventDefault(){}});
  await reply(view);
  const list = element('accounts'), cards = () => list.findAll('article');
  const card = id => cards().find(c=>c.dataset.accountId===id);
  const group = () => list.findAll('section').map(s=>[s.findAll('h2')[0].textContent, s.findAll('h3').map(h=>h.textContent)]);
  assert.deepEqual(group(), [['Claude',['bee@gmail.com','idle@example.test','used@example.test']], ['Codex',['zed@example.test']]]);
  const selected = () => cards().filter(c=>c.dataset.selected).map(c=>c.dataset.accountId);
  assert.deepEqual(selected(), [idle.id, codex.id], 'one Selected per provider');
  for (const c of cards().filter(c=>c.dataset.provider==='claude')) {
    assert.equal(c.findAll('progress').length, 2);
    assert.equal(c.querySelector('.reset-badge'), undefined, 'no credits on Claude rows');
    assert.equal(c.querySelector('.forecast'), undefined);
    assert.doesNotMatch(c.textContent, /reliable estimate|Warmup|credit|Learning/i);
  }
  assert.ok(card(codex.id).querySelector('.reset-badge'));
  assert.match(card(idle.id).textContent, /Pro.*Timer not started/);
  assert.match(card(idle.id).textContent, /Selected.*Weekly quota resets first/);
  assert.doesNotMatch(card(idle.id).textContent, /At pick/);
  assert.match(card(used.id).textContent, /^used@example\.testMax.*Weekly quota exhausted · waiting for weekly reset/);
  assert.equal(card(used.id).dataset.exhausted, 'true');
  assert.match(card('claude-bee.json').textContent, /Quota check failed: quota_http_503/);
  assert.equal(element('filter-all').getAttribute('aria-label'), 'All (4)');
  assert.equal(element('filter-weekly-exhausted').getAttribute('aria-label'), 'Weekly exhausted (1)');
  const activity = element('activity');
  assert.match(activity.textContent, /Claude · claude-opus-4.*Codex · gpt-5\.4.*Claude · claude-sonnet-4 · All Claude accounts look used up; CPA decided.*Pinned by the caller.*Only usable account/);
  assert.doesNotMatch(activity.textContent, /reliable estimate/);
  const mixed = {provider:'codex', model:'mixed-model', at, sequence:99, decision:{reason:'provider_not_exclusively_supported', candidates:[]}};
  element('refresh').click(); await reply({...view, accounts:accounts.map(a=>a.id===used.id ? {...a,last_error:'quota_http_503'} : a), history:{...view.history, decisions:[mixed,...decisions]}});
  assert.notEqual(card(used.id).dataset.exhausted, 'true', 'failed Claude check is not confirmed exhausted');
  assert.equal(element('filter-weekly-exhausted').getAttribute('aria-label'), 'Weekly exhausted (0)');
  assert.match(activity.firstChild.textContent, /Mixed or unsupported providers/);
  assert.doesNotMatch(activity.firstChild.textContent, /Codex · mixed-model/);
  element('refresh').click(); await reply(view);
  // A chosen model changes only its own provider's pick.
  element('model').value = 'claude-haiku-4'; element('model').handlers.change();
  assert.deepEqual(selected(), [idle.id, codex.id]);
  assert.match(card(idle.id).textContent, /Selected.*Only usable account/);
  element('model').value = 'gpt-5.4'; element('model').handlers.change();
  assert.deepEqual(selected(), [idle.id, codex.id]);
  assert.equal(card(codex.id).dataset.exhausted, 'true', 'model limit judged by its own provider pick');
  assert.notEqual(card(idle.id).dataset.exhausted, 'true');
  element('model').value = ''; element('model').handlers.change();
  element('search').value = 'zed'; element('search').handlers.input();
  assert.deepEqual(group().map(g=>g[0]), ['Codex']);
  element('search').value = ''; element('search').handlers.input();

  const pin = id => card(id).querySelector('.priority-pin');
  assert.match(pin(idle.id).getAttribute('aria-label'), /Manual priority for Claude account idle@example\.test/);
  pin(idle.id).click();
  assert.deepEqual(JSON.parse(requests.at(-1).options.body), {provider:'claude',action:'set',revision:'c1',auth_index:idle.auth_index,priority_key:idle.priority_key});
  await reply({ok:true});
  const both = {...view, manual_priority:{claude:{revision:'c2',auth_index:idle.auth_index}, codex:{revision:'x2',auth_index:codex.auth_index,paused:true}}};
  await reply(both);
  assert.match(element('priority-message').textContent, /Claude manual priority saved/);
  for (const [provider, name] of [['claude','idle@example.test'], ['codex','zed@example.test']]) {
    assert.equal(element('priority-notice-'+provider).hidden, false);
    assert.equal(element('priority-name-'+provider).textContent, name);
  }
  assert.equal(pin(idle.id).getAttribute('aria-pressed'), 'true');
  assert.equal(pin(codex.id).getAttribute('aria-pressed'), 'true');
  element('priority-clear-codex').click();
  assert.deepEqual(JSON.parse(requests.at(-1).options.body), {provider:'codex',action:'clear',revision:'x2'});
  await reply({ok:true});
  await reply({...both, manual_priority:{claude:both.manual_priority.claude}});
  assert.equal(element('priority-notice-codex').hidden, true);
  assert.equal(element('priority-notice-claude').hidden, false);
  assert.equal(pin(codex.id), undefined, 'an unavailable provider has no pins');
  element('open-history').click();
  await reply({summary:{}, accounts:{a:idle.id}, events:[{sequence:2,kind:'pick',provider:'claude',at,account:'a',reason:'claude_weekly_reset'},{sequence:1,kind:'pick',at,account:'a'}]});
  const rows = element('history-events').children.map(r=>r.textContent);
  assert.match(rows[0], /Picked idle@example\.test.*Claude · Weekly quota resets first/);
  assert.match(rows[1], /Codex/);
  const html = fs.readFileSync(require('node:path').join(__dirname,'../web/monitor.html'),'utf8');
  const docs = fs.readFileSync(require('node:path').join(__dirname,'../docs/monitor.md'),'utf8');
  for (const source of [html.match(/<dialog id="monitor-help"[\s\S]*?<\/dialog>/)[0], docs]) {
    assert.match(source, /account’s weekly quota/);
    assert.match(source, /used-up accounts are skipped[\s\S]*every Claude account is used up[\s\S]*CPA still decides/i);
    assert.match(source, /Claude’s replies[\s\S]*every 5 minutes/);
    assert.match(source, /priority numbers[\s\S]*do not order Claude accounts while the plugin is (on|enabled)/);
    assert.match(source, /no estimates, reset credits or warmup/);
    assert.ok(source.includes('All Claude accounts look used up; CPA decided') && source.includes('Weekly quota resets first'));
  }
  console.log('PASS monitor: Claude and Codex groups, per-provider Selected and manual priority, Claude rows without credits or estimates');
}

async function routingHistory() {
  const ids = new Map(), element = id => { if (!ids.has(id)) ids.set(id,new Element()); return ids.get(id); };
  const document = {hidden:false,documentElement:new Element(),createElement:tag=>new Element(tag),getElementById:element,addEventListener(){}};
  const requests = [], timers = new Map();
  let timerId = 0;
  const context = {document, URL, AbortController, location:{origin:'https://fixture.test'}, localStorage:{getItem:()=>null}, matchMedia:()=>({addEventListener(){}}),
    setTimeout(fn,delay){timers.set(++timerId,{fn,delay});return timerId;}, clearTimeout(id){timers.delete(id);},
    fetch(url,options){return new Promise(resolve=>requests.push({url,options,resolve}));},
  };
  context.window=context; context.parent=context;
  vm.runInNewContext(fs.readFileSync(require('node:path').join(__dirname,'../web/monitor.js'),'utf8'),context);
  const latest = () => requests.at(-1), path = '/v0/management/plugins/quota-first-router/history';
  const tick = () => new Promise(resolve=>setImmediate(resolve));
  const deliver = async (request, body, status=200) => { request.resolve({ok:status===200,status,json:async()=>body}); await tick(); };
  const at = '2026-03-01T10:00:00Z', sampled = '2026-03-01T09:55:00Z';
  const snapshot = {server_time:at,state:'healthy',accounts:[{id:'private-id',email:'visible@googlemail.com'}],history:{epoch:'one',decisions:[],incidents:[]}};
  const summary = {picks:12,switches:2,no_picks:3,failovers:1,failures:1,resets:2,early_refills:2};
  const page = {persistent:true,dropped:2,oldest_at:sampled,summary,accounts:{active:'private-id',retired123:'retired-private-id'},next_before:44,events:[
    {sequence:55,kind:'early_refill',at,account:'active',window:'five_hour',before_used:94,after_used:0,related_members:2},
    {sequence:54,kind:'early_refill',at,account:'retired123',window:'weekly',before_used:0,after_used:0,related_members:0},
    {sequence:53,kind:'early_refill',at,account:'active',window:'other',before_used:'94',after_used:null,related_members:-1},
    {sequence:52,kind:'delivery',at,model:'gpt-example',account:'active',outcome:'forwarded',selection_ref:'selection-1'},
    {sequence:51,kind:'delivery',at,account:'retired123',outcome:'empty_stream'},
    {sequence:50,kind:'delivery',at,account:'active',outcome:'failed_before_output'},
    {sequence:49,kind:'pick',at,model:'gpt-example',account:'active',from:'retired123',cause:'overload',reason:'gain',five_left:0.02,weekly_left:0,pending:0,eligible:2,candidates:[{account:'active',reason:'ready'},{account:'retired123',reason:'not_offered'},null,{account:'active',reason:'future_code'}],candidates_truncated:true},
    {sequence:48,kind:'no_pick',at,model:'gpt-example',reason:'no_usable_quota',candidates:['exhausted','free_plan_excluded','disabled','identity_changed','pinned_elsewhere','unknown','stale','reset_pending_refresh'].map(reason=>({account:'active',reason}))},
    {sequence:47,kind:'no_pick',at,model:'gpt-example',reason:'quota_unknown_delegate'},
    {sequence:46,kind:'execution',at,account:'retired123',failed:true,status:503},
    {sequence:45,kind:'execution',at,account:'active',failover:true,input_tokens:19513,output_tokens:21821,cached_tokens:12971},
    {sequence:44,kind:'reset',at,account:'active',window:'weekly',left:12,sampled_at:sampled,reset_at:at,demand:{picks:4,selected:1,eligible:2,excluded:1,not_offered:1,unknown:0,partial:true}},
    {sequence:43,kind:'delivery',at,account:'active',outcome:'interrupted'},
    {sequence:42,kind:'pick',at,account:'active',reason:'smart_recovery'},
  ]};
  const open = element('open-history'), dialog = element('routing-history'), close = element('close-history');
  const next = element('history-next'), events = element('history-events'), status = element('history-status'), retention = element('history-retention');
  const login = async () => {
    element('key').value='fixture-key';element('login').handlers.submit({preventDefault(){}});
    await deliver(latest(),snapshot);
  };
  open.click();assert.equal(requests.length,0,'history does not fetch without access');
  await login();
  element('open-help').click();element('monitor-help').close();
  assert.equal(requests.length,1,'login and help never preload history');
  open.click();const abandoned = latest();open.click();next.click();
  assert.equal(requests.length,2,'one history request at a time');
  assert.equal(dialog.open,true);
  assert.equal(abandoned.url,path);
  assert.equal(abandoned.options.headers.Authorization,'Bearer fixture-key');
  assert.equal(abandoned.options.cache,'no-store');
  assert.equal(abandoned.options.credentials,'same-origin');
  assert.equal(abandoned.options.redirect,'error');
  dialog.handlers.cancel({preventDefault(){}});
  assert.equal(abandoned.options.signal.aborted,true);
  assert.equal(dialog.open,false);
  assert.equal(open.focused,true);
  open.click();
  const first = latest();
  await deliver(abandoned,{},403);
  assert.equal(element('private').hidden,false,'late authorization error cannot close a new session');
  await deliver(first,page);
  assert.equal(next.hidden,false);
  assert.equal(events.children.length,14);
  assert.equal(events.findAll('time')[0].dateTime,at);
  assert.match(events.children[0].textContent,/Early refill detected · visible@gmail\.com.*5h.*94% used → 0% used.*2 other members confirmed in the same window in the prior 10 minutes; not proof of a provider-wide refill.*when the router observed it/);
  assert.match(events.children[1].textContent,/Weekly.*0% used → 0% used/);
  assert.doesNotMatch(events.children[1].textContent,/other members/);
  assert.match(events.children[2].textContent,/Unknown window.*use not reported → use not reported/);
  assert.match(events.textContent,/Switched from Account retired1 to visible@gmail\.com.*gpt-example.*Switch cause: Recent upstream error for this model.*Expected to fit more requests.*5h <0\.1% left.*Weekly 0% left.*0 pending at pick.*2 eligible/);
  assert.match(events.textContent,/No pick.*No observed usable quota.*No pick.*Quota unknown; delegated to CPA/);
  assert.match(events.textContent,/Execution failed on Account retired1.*HTTP 503.*Failover to visible@gmail\.com.*After a failed execution on another account for the same request trace/);
  assert.match(events.textContent,/Weekly window expired.*Last sample: 12% left.*Reset at/);
  assert.match(events.textContent,/Account evidence: visible@gmail\.com: Quota usable.*Account retired1: Not offered by CPA.*Reason unknown.*Account evidence is incomplete/);
  assert.match(events.textContent,/Quota exhausted.*Free plan excluded.*Account disabled.*Credential changed.*Pinned to another account.*Quota or eligibility unknown.*Quota observation is stale.*Reset passed; waiting for fresh quota/);
  assert.match(events.textContent,/Account evidence not recorded; this does not show why an account was or was not offered/);
  assert.match(events.textContent,/Sampled demand in 15 minutes before reset, across models: 4 picks.*1 selected.*2 eligible \(includes selected\).*1 excluded.*1 not offered.*0 unknown.*Partial evidence/);
  assert.match(events.textContent,/Output forwarded.*Selection reference: selection-1.*Combo observation, not proof the client received output or of new usage.*Empty stream.*Failed before output.*Stream interrupted.*Preferred another account after recent capacity pressure/);
  assert.doesNotMatch(events.textContent,/private-id|19513|21821|12971|wasted/i);
  assert.match(element('history-summary').textContent,/12 picks.*2 same-model switches.*3 no picks.*1 failover.*1 execution failure.*2 window expiries.*2 early refills/);
  assert.match(retention.textContent,/Up to 7 days.*Oldest event.*2 events dropped/);
  const summaryText = element('history-summary').textContent;
  element('refresh').click();await deliver(latest(),snapshot);
  assert.equal(requests.filter(r=>r.url===path).length,2,'refresh does not poll history');
  next.click(); const older = latest();next.click();
  assert.equal(latest(),older);
  assert.equal(older.url,path+'?before=44');
  await deliver(older,{secret:'raw failure'},503);
  assert.match(status.textContent,/HTTP 503/);
  assert.equal(next.textContent,'Try again');
  assert.equal(events.children.length,14,'pagination failure keeps the loaded page');
  next.click();assert.equal(latest().url,older.url);
  document.activeElement = next;
  await deliver(latest(),{...page,next_before:44,events:[page.events.find(e=>e.sequence===44),{sequence:41,kind:'pick',at,account:'active'}]});
  assert.equal(element('history-summary').textContent,summaryText,'retained summary does not sum overlapping pages');
  assert.equal(events.children.length,15,'overlapping pages add no duplicates');
  assert.equal(events.children.at(-1).focused,true,'paging moves focus to the first new event');
  assert.equal(next.hidden,true,'a repeated cursor cannot be requested again');
  const end = latest();next.click();assert.equal(latest(),end);
  close.click();assert.equal(events.children.length,0,'closing clears private event data');
  open.click();await deliver(latest(),{...page,persistent:false,storage_error:true,dropped:0,events:[],next_before:undefined});
  assert.match(status.textContent,/No routing events recorded/);
  assert.match(retention.textContent,/In-memory history.*Could not save history/);
  close.click();open.click();
  const last = latest();[...timers.values()].find(t=>t.delay===10000).fn();
  assert.equal(last.options.signal.aborted,true);
  await deliver(last,page);
  assert.match(status.textContent,/timed out/);
  assert.equal(events.children.length,0,'timed-out data is not displayed');
  next.click();
  const bodyPending = latest();let complete;
  bodyPending.resolve({ok:true,status:200,json:()=>new Promise(resolve=>{complete=resolve;})});await tick();
  element('signout').click();
  assert.equal(bodyPending.options.signal.aborted,true);
  complete(page);await tick();
  assert.equal(dialog.open,false);
  assert.equal(events.children.length,0);
  assert.equal(element('history-summary').textContent,'');
  await login();open.click();await deliver(latest(),{},401);
  assert.equal(dialog.open,false);
  assert.equal(element('private').hidden,true);
  assert.match(element('connection').textContent,/Management access was rejected/);
  await login();open.click();await deliver(latest(),page);
  element('refresh').click();await deliver(latest(),{},403);
  assert.equal(dialog.open,false,'denied monitor poll closes history too');
  assert.equal(events.children.length,0,'denied monitor poll clears private history');
  console.log('PASS monitor: on-demand history, event explanations, paging, retry, close, timeout and auth races');
}

main().then(routingOrder).then(claudeRouting).then(routingHistory).catch(error=>{console.error(error);process.exitCode=1;});
