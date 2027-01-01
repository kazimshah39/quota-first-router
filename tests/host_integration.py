"""Synthetic integration against a supplied CPA binary.
Runs in a disposable network-isolated container; no personal credentials.
"""
import argparse
import base64
import concurrent.futures
import datetime
import hashlib
import http.server
import http.client
import json
import os
from pathlib import Path
import signal
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request

PLUGIN = 'quota-first-router'
BASE = '/v0/management/plugins/' + PLUGIN
MODEL = 'gpt-6-luna'
PRIORITY_OTHER_MODEL = 'gpt-5.6-luna'
PRIORITY_LEASE_SECONDS = 3  # Production CPA lease; the fixture does not configure it.
IMAGE = 'golang:1.26-bookworm@sha256:a688600ca24f8a4d3ca77f95b0dd40704a9fc787c826660eb7ba0b641b8b175d'


def run_warmup_probe(mode, lifecycle, root, api, status, wait, messages, started, release):
    import base64

    path = '/v0/management/plugins/test-warmup-probe/enabled'
    target, other = 'b-sooner.json', 'a-later.json'
    assert {target, other} <= status()['accounts'].keys()
    is_stream = mode == 'execute_stream'

    def stage(auth, prompt, model=MODEL):
        result = root / 'probe-result.json'
        result.unlink(missing_ok=True)
        body = json.dumps({'model': model, 'input': prompt, 'store': False, 'stream': is_stream,
                           'max_output_tokens': 16})
        (root / 'probe-request.json').write_text(json.dumps({
            'entry_protocol': 'openai-response', 'exit_protocol': 'openai-response',
            'auth_id': auth, 'forced_provider': 'codex', 'model': model, 'stream': is_stream,
            'timeout_ms': 1000,  # Negative control: not a supported model-RPC timeout field.
            'body': base64.b64encode(body.encode()).decode()}))
        api(path, {'enabled': True}, 'PATCH')
        return result

    result = stage(target, 'Synthetic pinned warmup check')
    response = wait(lambda: result.is_file() and json.loads(result.read_bytes()), 'pinned model RPC')
    assert response['ok'] and messages == ['b-sooner'], (response, messages)
    if is_stream:
        wait(lambda: (root / 'probe-close.json').is_file(), 'drained and closed response stream')
        payload = b''.join(base64.b64decode(chunk.get('payload') or '') for chunk in (
            json.loads(line)['result'] for line in (root / 'probe-chunks.jsonl').read_text().splitlines()))
        assert b'response.completed' in payload, payload
    else:
        body = json.loads(base64.b64decode(response['result']['body']))
        assert body['status'] == 'completed', body
    models = json.loads((root / 'probe-models.json').read_bytes())['result']['credentials']
    assert any(row['id'] == target and MODEL in row['models'] for row in models)
    api(path, {'enabled': False}, 'PATCH')

    def refused(auth, label, model=MODEL):
        result = stage(auth, label, model)
        response = wait(lambda: result.is_file() and json.loads(result.read_bytes()), label)
        assert not response['ok'] and messages == ['b-sooner'], (response, messages)
        api(path, {'enabled': False}, 'PATCH')

    refused('absent.json', 'missing auth model RPC')
    refused(target, 'unavailable model RPC', 'nonexistent-fixture-model')
    auth_status = '/v0/management/auth-files/status'
    api(auth_status, {'name': target, 'disabled': True}, 'PATCH')
    refused(target, 'disabled pinned auth RPC')
    api(auth_status, {'name': target, 'disabled': False}, 'PATCH')

    result = stage(target, 'QFR_BLOCK_PROBE')
    assert started.wait(5), 'blocked before-headers probe never reached intended fake upstream'
    assert messages == ['b-sooner', 'b-sooner']
    (root / 'probe-request.json').unlink()  # Prevent a second probe if the host reloads/reconfigures.
    reconfigure_entered = root / 'probe-reconfigure.entered'
    reconfigure_entered.unlink(missing_ok=True)
    change = (path, {'enabled': False}) if lifecycle == 'disable' else (
        '/v0/management/plugins/test-warmup-probe/config', {'probe_revision': 2})
    with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
        update = pool.submit(api, *change, 'PATCH')
        try:
            # Do not let the synthetic server finish the request until the host
            # has had a chance to cancel it. The plugin joins the native caller.
            if lifecycle == 'reconfigure':
                wait(reconfigure_entered.is_file, 'CPA entered plugin.reconfigure', timeout=3)
            wait(lambda: result.is_file() and result.stat().st_size > 0,
                 'background model RPC ended during ' + lifecycle, timeout=3)
            bounded = True
        except AssertionError:
            bounded = False
        finally:
            release.set()
        update.result(timeout=10)
    wait(lambda: result.is_file() and result.stat().st_size > 0, 'background callback after fixture release')
    assert lifecycle != 'reconfigure' or reconfigure_entered.is_file(), 'CPA never entered reconfigure'
    assert messages == ['b-sooner', 'b-sooner'], messages
    print(json.dumps({'mode': mode, 'lifecycle': lifecycle, 'exact_pin': True, 'terminal_response': True,
                      'no_fallback_on_ineligible_target': True, 'callback_ended_before_provider_response': bounded}), flush=True)
    if not bounded:
        raise AssertionError(f'CPA background model RPC did not return during {lifecycle} while upstream was stalled before headers')


def check_smart(view):
    assert view['routing_mode'] == view['selection_policy'] == 'smart', view
    assert 'weekly_reset_priority' not in view and 'weekly_reset_priority_hours' not in view, view


def run_manual_priority(api, status, wait, configure, resets, failures, messages, upstream_requests, errors):
    automatic, replacement, lower = 'b-sooner', 'c-third', 'd-backup'
    path = BASE + '/manual-priority'
    files = json.loads(api('/v0/management/auth-files'))['files']
    indices = {f['name']: f['auth_index'] for f in files}
    assert set(indices) == {a + '.json' for a in resets} and len(set(indices.values())) == 4, indices
    expected = []

    def monitor():
        view = json.loads(api(BASE + '/monitor'))
        state = view['manual_priority']['codex']
        assert isinstance(state['revision'], str) and state['revision'], state
        return state, {r['id']: r for r in view['accounts']}

    def selected(account):
        state, _ = monitor()
        if account is None:
            assert 'auth_index' not in state, state
        else:
            assert state['auth_index'] == indices[account + '.json'] and not state.get('paused'), state
            assert datetime.datetime.fromisoformat(state['until']).timestamp() == resets[account], state
        return state['revision']

    def change(account, *, after_poll=False):
        state, rows = monitor()
        body = {'provider': 'codex', 'action': 'clear', 'revision': state['revision']}
        if account is not None:
            row = rows[account + '.json']
            assert row['priority_key'] and row['auth_index'] == indices[row['id']], row
            body.update(action='set', auth_index=row['auth_index'], priority_key=row['priority_key'])
            if after_poll:
                # Submit the original card, not a fresh action from the later poll.
                wait(lambda: monitor()[1][row['id']]['quota']['read_at'] != row['quota']['read_at'],
                     'same-window quota refresh before pin', timeout=75)
        result = json.loads(api(path, body))
        assert result.get('ok') is True, result
        assert selected(account) != state['revision'], state

    def route(account, reason, model=MODEL, retry_from=None):
        prompt = 'QFR_MANUAL_' + str(len(expected))
        if retry_from:
            expected.append((retry_from, prompt))
        expected.append((account, prompt))
        raw = api('/v1/responses', {'model': model, 'input': prompt}, management=False)
        assert json.loads(raw)['output'][0]['content'][0]['text'] == account, messages
        assert messages == [a for a, _ in expected], messages
        decision = status()['last_decision']
        assert (decision['auth_id'], decision['reason']) == (account + '.json', reason), decision

    wait(lambda: PRIORITY_OTHER_MODEL in {m['id'] for m in json.loads(api('/v1/models', management=False))['data']},
         'manual priority fallback model registered')
    check_smart(status())
    check_smart(json.loads(api(BASE + '/monitor')))
    selected(None)
    _, rows = monitor()
    assert rows[lower + '.json']['priority'] < rows[automatic + '.json']['priority'], rows
    assert all(rows[name].get('priority_key') for name in indices), rows
    assert all(row['smart']['status'] == 'learning' for row in rows.values()), 'no matched activity evidence'
    route(automatic, 'smart_reset')
    wait(lambda: status()['usage']['completed'] >= 1, 'reported local generation')
    assert status()['usage']['output_tokens'] == 1, status()['usage']

    try:
        api(path, {'provider': 'codex', 'action': 'clear', 'revision': selected(None)}, management=False)
        raise AssertionError('ordinary client accepted as management')
    except urllib.error.HTTPError as exc:
        assert exc.code in (401, 403), exc.code
    change(lower, after_poll=True)
    route(lower, 'manual_priority')
    history = lambda: json.loads(api(BASE + '/history'))
    wait(lambda: history()['summary']['completed'] >= 2, 'confirmed usage before reload')
    saved = history()
    assert saved['persistent'] and not saved['storage_error'] and saved['summary']['switches'] == 1, saved['summary']
    configure()
    restored = history()
    assert restored['persistent'] and not restored['storage_error'] and restored['events'] == saved['events'], 'lost history on reload'
    check_smart(status())
    selected(lower)
    # CPA excludes D for this model only. Falling back must not clear the choice.
    route(automatic, 'smart_reset', PRIORITY_OTHER_MODEL)
    route(lower, 'manual_priority')
    old_revision = selected(lower)
    change(replacement)
    try:
        api(path, {'provider': 'codex', 'action': 'clear', 'revision': old_revision})
        raise AssertionError('stale clear replaced the current choice')
    except urllib.error.HTTPError as exc:
        assert json.loads(exc.read())['code'] == 'stale_priority', exc.code
    route(replacement, 'manual_priority')
    change(None)
    route(automatic, 'smart_reset')
    configure()  # Restore one-minute polling before checking the 429 event.
    selected(None)
    change(lower)
    failures.add(lower)
    route(automatic, 'smart_reset', retry_from=lower)
    # The usage event must end the preference before the next quota poll.
    wait(lambda: 'auth_index' not in monitor()[0], 'manual priority ended after 429', timeout=8)
    wait(lambda: history()['summary']['failovers'] == 1, 'reported same-trace failover after 429', timeout=8)
    assert history()['summary']['failures'] == 1, 'failed execution not counted once'
    assert messages == [a for a, _ in expected] and not errors, (messages, errors)
    assert all(prompt in json.dumps(req['input']) for (_, prompt), req in zip(expected, upstream_requests, strict=True)), upstream_requests
    print('PASS manual priority: smart routing, choice survives reconfiguration, '
          'same-window poll, model fallback, replace, stale clear, clear, 429 retry and automatic end, no extra inference', flush=True)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--cpa', required=True)
    parser.add_argument('--library', required=True)
    parser.add_argument('--warmup-probe', choices=['execute', 'execute_stream', 'verify', 'feature', 'idle-feature', 'safe-failure', 'upgrade', 'timer-correction', 'priority'], help='Test warmup against the synthetic provider (priority requires the patched CPA and router)')
    parser.add_argument('--probe-lifecycle', choices=['disable', 'reconfigure'], default='disable')
    parser.add_argument('--reset-credits', action='store_true', help='Test manual reset credits using only the synthetic provider')
    parser.add_argument('--early-recovery', action='store_true', help='Test weekly cooldown recovery using normal requests and the synthetic provider')
    parser.add_argument('--manual-priority', action='store_true', help='Test manual routing priority with the isolated synthetic provider')
    parser.add_argument('--routing-strategy', action='store_true', help='Test routing strategy diagnostics in isolation')
    parser.add_argument('--combo-library', help='Run the isolated Combo delivery-history fixture with this library')
    parser.add_argument('--native-isolated', action='store_true', help='Run natively inside a Linux bubblewrap network namespace')
    args = parser.parse_args()
    if args.routing_strategy and (args.combo_library or args.warmup_probe or args.reset_credits or args.early_recovery or args.manual_priority):
        parser.error('--routing-strategy runs separately')
    if args.combo_library and (args.warmup_probe or args.reset_credits or args.early_recovery or args.manual_priority):
        parser.error('--combo-library runs separately')
    if args.manual_priority and (args.warmup_probe or args.reset_credits or args.early_recovery):
        parser.error('--manual-priority runs separately with warmup off')
    if args.early_recovery and (args.warmup_probe or args.reset_credits):
        parser.error('--early-recovery runs separately with warmup off and no manual reset')
    if args.native_isolated and os.environ.get('QFR_NATIVE_CHILD') != '1':
        from native_namespace_fixture import launch
        launch(args)
        return
    if args.native_isolated:
        from native_namespace_fixture import verify_namespace
        verify_namespace()
    if not args.native_isolated and os.environ.get('QFR_ISOLATED') != '1':
        root = Path(__file__).resolve().parents[1]
        ui_fixture = os.environ.get('QFR_UI_FIXTURE') == '1' and not (args.warmup_probe or args.early_recovery or args.manual_priority or args.combo_library)
        network = ['--network', 'bridge', '-p', '127.0.0.1:18319:18318', '-p', '127.0.0.1:18444:443'] if ui_fixture else ['--network', 'none']
        subprocess.run(['docker', 'run', '--rm', *network,
                        '-e', 'QFR_UI_FIXTURE=' + ('1' if ui_fixture else '0'),
                        '--add-host', 'chatgpt.com:127.0.0.1',
                        '-e', 'QFR_ISOLATED=1', '-e', 'SOAK_SECONDS=' + os.environ.get('SOAK_SECONDS', '0'),
                        '-v', f'{root}:/project:ro',
                        '-v', f'{Path(args.cpa).resolve()}:/cpa:ro',
                        '-v', f'{Path(args.library).resolve()}:/qfr-library.so:ro',
                        *(['-v', f'{Path(args.combo_library).resolve()}:/combo-library.so:ro'] if args.combo_library else []),
                        '-w', '/project', IMAGE, 'python3', 'tests/host_integration.py',
                        '--cpa', '/cpa', '--library', '/qfr-library.so',
                        *(['--warmup-probe', args.warmup_probe, '--probe-lifecycle', args.probe_lifecycle]
                          if args.warmup_probe else []), *(['--reset-credits'] if args.reset_credits else []),
                        *(['--early-recovery'] if args.early_recovery else []),
                        *(['--manual-priority'] if args.manual_priority else []),
                        *(['--routing-strategy'] if args.routing_strategy else []),
                        *(['--combo-library', '/combo-library.so'] if args.combo_library else [])], check=True)
        return
    accounts = {'a-later': [20, 120], 'b-sooner': [20, 20], 'c-third': [20, 60], 'd-backup': [10, 180]}
    backup_weekly_seconds = 28800
    exhausted = set()
    weekly = set()
    failures = set()
    failure_status = 429
    rss_samples = []
    quota_error = False
    messages = []
    quota_calls = []
    errors = []
    upstream_requests = []
    cancellation_started = threading.Event()
    probe_started = threading.Event()
    probe_release = threading.Event()
    probe_disconnected = threading.Event()
    upgrade = args.warmup_probe == 'upgrade'
    correction = args.warmup_probe == 'timer-correction'
    priority = args.warmup_probe == 'priority'
    normal_started, normal_release = threading.Event(), threading.Event()
    priority_a_release = threading.Event()
    priority_b_upstream = threading.Event()
    priority_probe_arrived = priority_b_arrived = priority_probe_closed = None
    priority_probe_replied = threading.Event()
    priority_probe_disconnected = threading.Event()
    warmup_e2e = upgrade or correction or priority or args.warmup_probe in ('feature', 'idle-feature', 'safe-failure')
    safe_failure = args.warmup_probe == 'safe-failure'
    already_idle = upgrade or correction or priority or args.warmup_probe in ('idle-feature', 'safe-failure')
    member_pair = upgrade or args.warmup_probe == 'feature'
    targets = {'a-later', 'b-sooner'} if member_pair else {'b-sooner'}
    workspaces = {a: 'shared-team' if member_pair and a in targets else a for a in accounts}
    tokens = {a: 'synthetic-' + a for a in accounts}
    recovery_models = {'b-sooner': MODEL, 'a-later': PRIORITY_OTHER_MODEL}
    recovery_until = int(time.time()) + 3 * 86400
    if args.early_recovery:
        # Independent trials share quota polls. Each account wins normal reset
        # order for its own model; C is the common, healthy fallback.
        accounts['a-later'][1] = 30
    if args.early_recovery or args.manual_priority:
        workspaces = {a: 'workspace-' + a for a in accounts}
    if args.manual_priority:
        # Re-reading the same window after a plugin reload must not extend it.
        manual_start = int(time.time())
        manual_resets = {a: manual_start + minutes * 60 for a, (_, minutes) in accounts.items()}
    member_fixture = warmup_e2e or args.reset_credits or args.early_recovery or args.manual_priority or bool(args.combo_library)
    if member_fixture:
        tokens = {a: 'e30.' + base64.urlsafe_b64encode(json.dumps({'https://api.openai.com/auth': {
            'chatgpt_account_id': workspace, 'chatgpt_user_id': a}}).encode()).decode().rstrip('=') + '.fixture'
            for a, workspace in workspaces.items()}
    token_accounts = {token: account for account, token in tokens.items()}
    member_keys = {a: hashlib.sha256(f'codex-member\0{workspace}\0{a}'.encode()).hexdigest()
                   for a, workspace in workspaces.items()}
    fixture_reset = None
    activated = {}
    reset_calls = []
    reset_bank = {'b-sooner': 1}
    free_plans = {'d-backup'} if warmup_e2e else set()

    class Fixture(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def send(self, code, payload, content_type='application/json'):
            raw = json.dumps(payload).encode() if not isinstance(payload, bytes) else payload
            self.send_response(code)
            self.send_header('Content-Type', content_type)
            self.send_header('Content-Length', str(len(raw)))
            try:
                self.end_headers()
                self.wfile.write(raw)
            except (BrokenPipeError, ConnectionResetError, ssl.SSLEOFError):
                pass  # Expected when the synthetic cancellation client disconnects.

        def account(self):
            account = token_accounts.get(self.headers.get('Authorization', '').removeprefix('Bearer '))
            if account not in accounts:
                errors.append('unknown account')
            return account

        def do_GET(self):
            nonlocal fixture_reset
            if self.path == '/backend-api/wham/rate-limit-reset-credits' and args.reset_credits:
                account = self.account()
                assert self.headers.get('ChatGPT-Account-ID') == workspaces[account]
                count = reset_bank.get(account, 0)
                credits = [{'id': 'fixture-used', 'status': 'redeemed', 'expires_at': '2020-01-01T00:00:00Z'}] if account == 'b-sooner' else []
                if count:
                    credits.append({'id': 'fixture-credit', 'status': 'available', 'reset_type': 'codex_rate_limits',
                                    'expires_at': '2099-01-01T00:00:00Z'})
                return self.send(200, {'available_count': count, 'credits': credits})
            if self.path != '/backend-api/wham/usage':
                errors.append('unexpected quota path ' + self.path)
                return self.send(404, {})
            account = self.account()
            quota_calls.append(account)
            if quota_error:
                return self.send(503, {'error': 'fixture'})
            plan = 'free' if account in free_plans else 'plus'
            if args.manual_priority:
                assert self.headers.get('ChatGPT-Account-ID') == workspaces[account]
                blocked = account in exhausted
                return self.send(200, {'plan_type': plan,
                    'rate_limit': {'allowed': not blocked, 'limit_reached': blocked,
                    'primary_window': {'used_percent': 100 if blocked else 20, 'limit_window_seconds': 18000,
                                       'reset_at': manual_resets[account]},
                    'secondary_window': {'used_percent': 10, 'limit_window_seconds': 604800,
                                         'reset_at': manual_start + (8 if account == 'a-later' else 48) * 3600}}})
            if args.early_recovery:
                assert self.headers.get('ChatGPT-Account-ID') == workspaces[account]
                now = int(time.time())
                blocked = account in weekly
                recovered = account in activated
                # A near boundary schedules the first checks on the 30s roster
                # tick without violating the 1m minimum poll_interval setting.
                five_hour_reset = now + (20 if account in recovery_models and not recovered else accounts[account][1] * 60)
                return self.send(200, {'plan_type': plan,
                    'rate_limit_reset_credits': {'available_count': reset_bank.get(account, 0)},
                    'rate_limit': {'allowed': not blocked, 'limit_reached': blocked,
                    'primary_window': {'used_percent': 20, 'limit_window_seconds': 18000,
                                       'reset_at': five_hour_reset},
                    'secondary_window': {'used_percent': 100 if blocked else 0 if recovered else 80,
                                         'limit_window_seconds': 604800,
                                         'reset_at': now + 604800 if recovered else recovery_until}}})
            if warmup_e2e:
                now = int(time.time())
                if fixture_reset is None:
                    # The first 30s roster tick can land within the reset grace.
                    fixture_reset = now - 1 if already_idle else now + 5
                reset = activated.get(account, fixture_reset if now < fixture_reset else now + 18000)
                used = 60 if now < fixture_reset else 1 if account in activated else 0
                control_account = priority and account == 'a-later'
                if control_account:
                    used, reset = 20, fixture_reset + 1800
                return self.send(200, {'plan_type': 'team' if account in targets else plan,
                    'credits': {'has_credits': False, 'unlimited': False},
                    'rate_limit': {'allowed': True, 'limit_reached': False,
                    'primary_window': {'used_percent': used, 'limit_window_seconds': 18000, 'reset_at': reset},
                    'secondary_window': {'used_percent': 5 if account in targets or account in free_plans or control_account else 100,
                                         'limit_window_seconds': 604800,
                                         'reset_after_seconds': 86400}}})
            return self.send(200, {'plan_type': plan,
                **({'rate_limit_reset_credits': {'available_count': reset_bank.get(account, 0)}} if args.reset_credits else {}),
                'rate_limit': {
                'allowed': True if not args.reset_credits else account not in exhausted,
                **({'limit_reached': account in exhausted} if args.reset_credits else {}),
                'primary_window': {'used_percent': 100 if account in exhausted else 0 if account in activated else 20,
                                   'limit_window_seconds': 18000,
                                   'reset_at': int(time.time()) + accounts[account][1] * 60},
                'secondary_window': {'used_percent': 100 if account in weekly else 10,
                                     'limit_window_seconds': 604800,
                                     **({'reset_at': int(time.time()) + (backup_weekly_seconds if account == 'd-backup' else 172800)} if args.reset_credits or args.combo_library else {'reset_after_seconds': backup_weekly_seconds if account == 'd-backup' else 172800})}}})

        def do_POST(self):
            nonlocal quota_error, priority_probe_arrived, priority_b_arrived, priority_probe_closed
            if self.path == '/fixture' and os.environ.get('QFR_UI_FIXTURE') == '1':
                command = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                quota_error = command.get('quota_error', False)
                exhausted.clear(); exhausted.update(command.get('exhausted', []))
                return self.send(200, {'ok':True})
            if self.path == '/backend-api/wham/rate-limit-reset-credits/consume' and args.reset_credits:
                account = self.account()
                request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                assert account == 'b-sooner' and self.headers.get('ChatGPT-Account-ID') == workspaces[account]
                assert request['credit_id'] == 'fixture-credit' and len(request['redeem_request_id']) == 36
                reset_calls.append(account)
                assert reset_bank[account] == 1
                reset_bank[account] = 0
                # Leave the first usage response exhausted, as during propagation.
                activated[account] = True
                return self.send(200, {'code': 'reset', 'windows_reset': 2})
            if self.path != '/backend-api/codex/responses':
                errors.append('unexpected request path ' + self.path)
                return self.send(404, {})
            account = self.account()
            request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            messages.append(account)
            upstream_requests.append(request)
            text = json.dumps(request.get('input'))
            if args.manual_priority:
                assert self.headers.get('ChatGPT-Account-ID') == workspaces[account]
                if account in failures:
                    exhausted.add(account)
                    return self.send(429, {'error': {'type': 'usage_limit_reached', 'message': 'five-hour fixture limit',
                                      'limit_window_minutes': 300, 'resets_at': manual_resets[account]}})
            if args.early_recovery:
                assert self.headers.get('ChatGPT-Account-ID') == workspaces[account]
                if 'QFR_HOLD_TRIAL' in text and account == 'b-sooner':
                    normal_started.set()
                    assert normal_release.wait(15), 'held recovery trial timed out'
                if account in failures:
                    return self.send(429, {'error': {'type': 'usage_limit_reached', 'message': 'weekly fixture limit',
                                      'limit_window_minutes': 10080, 'resets_at': recovery_until}})
            if priority and 'QFR_WAIT_FOR_WARMUP' in text:
                assert account == 'b-sooner' and request['model'] == MODEL, (account, request)
                priority_b_arrived = time.monotonic()
                priority_b_upstream.set()
            if warmup_e2e and '"ping"' in text:
                assert 'max_output_tokens' not in request and request['store'] is False
                assert request['instructions'] == 'Reply only with OK.'
                assert self.headers.get('ChatGPT-Account-ID') == workspaces[account]
                if priority:
                    assert account == 'b-sooner' and request['model'] == MODEL, (account, request)
                    assert not probe_started.is_set(), 'unexpected duplicate warmup'
                    priority_probe_arrived = time.monotonic()
                    probe_started.set()
                    self.connection.settimeout(5)
                    try:
                        disconnected = not self.connection.recv(1)
                    except (ConnectionResetError, ssl.SSLEOFError):
                        disconnected = True
                    except TimeoutError:
                        disconnected = False
                    finally:
                        self.connection.settimeout(None)
                    if disconnected:
                        priority_probe_closed = time.monotonic()
                        priority_probe_disconnected.set()
                        return
                    assert probe_release.wait(10), 'priority warmup fixture was never released'
                if safe_failure:
                    probe_started.set()
                    probe_release.wait(8)
                    return self.send(429, {'error': {'type': 'usage_limit_reached', 'message': 'warmup-only failure', 'resets_at': int(time.time()) + 60}})
            if warmup_e2e and (not priority or '"ping"' in text):
                activated[account] = int(time.time()) + 18000
            if 'QFR_CANCEL' in json.dumps(request.get('input')):
                cancellation_started.set()
                time.sleep(1)
            if args.warmup_probe == 'verify' and len(messages) == 2:
                probe_started.set()
                self.connection.settimeout(8)
                try:
                    if not self.connection.recv(1):
                        probe_disconnected.set()
                except (ConnectionResetError, ssl.SSLEOFError):
                    probe_disconnected.set()
                except TimeoutError:
                    pass
                return
            if args.warmup_probe and 'QFR_BLOCK_PROBE' in json.dumps(request.get('input')):
                probe_started.set()
                probe_release.wait(12)  # Fixture escape hatch if CPA cannot cancel or disable.
            if account in failures:
                return self.send(failure_status, {'error': {'type': 'usage_limit_reached' if failure_status == 429 else 'server_error',  'message': 'fixture failure', 'limit_window_minutes': 300, 'resets_at': int(time.time()) + (3600 if args.reset_credits else 60)}})
            empty_combo = bool(args.combo_library and 'QFR_COMBO_EMPTY' in text)
            response = {'id': 'resp_fixture', 'object': 'response', 'status': 'completed', 'model': request['model'] if priority or args.early_recovery or args.manual_priority else MODEL,
                        'output': [{'id': 'msg_fixture', 'type': 'message', 'role': 'assistant', 'status': 'completed',
                                    'content': [{'type': 'output_text', 'text': account, 'annotations': []}]}],
                        'usage': {'input_tokens': 1, 'output_tokens': 1, 'total_tokens': 2}}
            events = [
                {'type': 'response.created', 'response': dict(response, status='in_progress', output=[])},
                {'type': 'response.output_text.delta', 'output_index': 0, 'content_index': 0, 'delta': account},
                {'type': 'response.completed', 'response': response}]
            if empty_combo:
                response['output'] = []
                events = [events[0], events[-1]]
            chunks = [('data: ' + json.dumps(event) + '\n\n').encode() for event in events]
            if priority and 'QFR_PRIORITY_STREAM_' in text:
                is_b = 'QFR_PRIORITY_STREAM_B' in text
                expected = ('b-sooner', MODEL) if is_b else ('a-later', PRIORITY_OTHER_MODEL)
                assert (account, request['model']) == expected, (account, request)
                # CPA may need the next data frame to flush a data-only delta.
                done = {'type': 'response.output_text.done', 'text': account}
                chunks.insert(-1, ('data: ' + json.dumps(done) + '\n\n').encode())
                self.send_response(200)
                self.send_header('Content-Type', 'text/event-stream')
                self.send_header('Content-Length', str(sum(map(len, chunks))))
                self.end_headers()
                self.wfile.writelines(chunks[:-1])
                self.wfile.flush()
                release = normal_release if is_b else priority_a_release
                assert release.wait(105), 'held synthetic stream timed out'
                return self.wfile.write(chunks[-1])
            if priority and '"ping"' in text:
                priority_probe_replied.set()
            return self.send(200, b''.join(chunks), 'text/event-stream')

    with tempfile.TemporaryDirectory(prefix='qfr-integration-') as directory:
        root = Path(directory)
        cert, key = root / 'cert.pem', root / 'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-keyout', str(key), '-out', str(cert), '-subj', '/CN=chatgpt.com',
                        '-addext', 'subjectAltName=DNS:chatgpt.com'], check=True, capture_output=True)
        server = http.server.ThreadingHTTPServer(('127.0.0.1', 0 if args.native_isolated else 443), Fixture)
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(cert, key)
        server.socket = tls.wrap_socket(server.socket, server_side=True)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        if args.native_isolated:
            from native_namespace_fixture import start_proxy
            proxy = start_proxy(server.server_address)
            proxy_url = f'http://127.0.0.1:{proxy.server_port}'
        auths = root / 'auths'
        plugins = root / 'plugins'
        auths.mkdir()
        plugins.mkdir()
        warmup_state = root / 'warmup-state'
        journal = warmup_state / 'warmup-journal.json'
        plugin_settings = f'      proxy_url: {proxy_url}\n' if args.native_isolated else ''
        if member_fixture:
            warmup_state.mkdir(mode=0o700)
            plugin_settings += (f'      warmup_cpa_url: http://127.0.0.1:18318\n'
                               f'      warmup_state_dir: {warmup_state}\n')
            files = {'cpa-management.key': 'synthetic-management-key'}
            if warmup_e2e:
                plugin_settings += '      warmup_after_reset: true\n'
                now = int(time.time())
                saved = {}
                if upgrade:
                    saved = {member_keys[a]: {'claim': now - 7 * 3600, 'attempted_at': now - 7 * 3600} for a in targets}
                if correction:
                    saved[member_keys['b-sooner']] = {'claim': now - 120, 'attempted_at': now - 120,
                                                     'active_end': now + 10800, 'active_read': now - 60}
                files.update({'warmup-attempts.lock': '', journal.name: json.dumps(saved)})
            if args.early_recovery or args.manual_priority or args.combo_library:
                plugin_settings += '      warmup_after_reset: false\n      poll_interval: 1m\n'
            for filename, value in files.items():
                f = warmup_state / filename
                f.touch(mode=0o600)
                f.write_text(value)
        for account, (tier, _) in accounts.items():
            # In priority mode only B can serve MODEL and only A can serve the control model.
            excluded = [model for model, owner in ((MODEL, 'b-sooner'), (PRIORITY_OTHER_MODEL, 'a-later'))
                        if account != owner] if priority else []
            if args.manual_priority and account == 'd-backup':
                excluded = [PRIORITY_OTHER_MODEL]
            if args.early_recovery and account in recovery_models:
                excluded = [model for owner, model in recovery_models.items() if owner != account]
            (auths / (account + '.json')).write_text(json.dumps({
                'type': 'codex', 'access_token': tokens[account], 'account_id': workspaces[account],
                'email': account + '@example.invalid', 'expired': '2099-01-01T00:00:00Z',
                'disabled': False, 'priority': tier,
                **({'proxy_url': proxy_url} if args.native_isolated else {}),
                **({'excluded_models': excluded} if excluded else {})}))
        (plugins / (PLUGIN + '.so')).write_bytes(Path(args.library).read_bytes())
        if args.combo_library:
            (plugins / 'cpa-combo-access.so').write_bytes(Path(args.combo_library).read_bytes())
            from combo_history_fixture import start_fallback
            fallback_server = start_fallback()
        source_root = Path(__file__).resolve().parents[1]
        subprocess.run(['gcc', '-shared', '-fPIC', str(source_root / 'tests/competing_scheduler.c'), '-o', str(plugins / 'test-scheduler.so')], check=True)
        if args.warmup_probe:
            subprocess.run(['gcc', '-shared', '-fPIC', '-pthread', '-Wall', '-Wextra', '-Werror',
                            str(source_root / 'tests/warmup_host_probe.c'), str(source_root / 'bridge.c'), '-o', str(plugins / 'test-warmup-probe.so')], check=True)
        config = root / 'config.yaml'
        config.write_text(f'''config-version: 8
server:
  host: {'0.0.0.0' if os.environ.get('QFR_UI_FIXTURE') == '1' else '127.0.0.1'}
  port: 18318
management:
  allow-remote: {'true' if os.environ.get('QFR_UI_FIXTURE') == '1' else 'false'}
  secret-key: synthetic-management-key
  disable-control-panel: true
oauth:
  auth-dir: {auths}
access:
  api-keys: [synthetic-client-key]
observability:
  usage:
    usage-statistics-enabled: true
routing:
  strategy: fill-first
  session-affinity: false
  retry:
    request-retry: 0
    max-retry-interval: 1
plugins:
  enabled: true
  dir: {plugins}
  configs:
    {PLUGIN}:
      enabled: true
      priority: 100
{plugin_settings}    test-scheduler:
      enabled: false
      priority: 200
'''+('''    test-warmup-probe:
      enabled: false
      priority: -100
''' if args.warmup_probe else '') + (f'''    cpa-combo-access:
      enabled: true
      state_file: {plugins}/data/combo.json
api-keys:
  openai-compatibility:
    - name: fixture-fallback
      base-url: http://127.0.0.1:{fallback_server.server_port}/v1
      keys:
        - api-key: synthetic-fallback-key
      models:
        - name: fixture-fallback
          alias: fixture-fallback
''' if args.combo_library else ''))
        env = dict(os.environ, SSL_CERT_FILE=str(cert), GOMEMLIMIT='256MiB', GOGC='20')
        if args.warmup_probe:
            env['QFR_TEST_MODEL_RPC'] = 'host.model.' + args.warmup_probe
        for k in list(env):
            if k.lower().endswith('_proxy'):
                del env[k]
        log = (root / 'host.log').open('w+')
        proc = subprocess.Popen([args.cpa, '--config', str(config), '--local-model'], cwd=root,
                                env=env, stdout=log, stderr=subprocess.STDOUT)
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

        def api(path, body=None, method=None, management=True, timeout=15):
            token = 'synthetic-management-key' if management else 'synthetic-client-key'
            request = urllib.request.Request('http://127.0.0.1:18318' + path,
                data=None if body is None else json.dumps(body).encode(),
                headers={'Authorization': 'Bearer ' + token, 'Content-Type': 'application/json'},
                method=method or ('GET' if body is None else 'POST'))
            with opener.open(request, timeout=timeout) as response:
                return response.read()

        def status():
            return json.loads(api(BASE + '/status'))

        def wait(check, label, timeout=30):
            deadline = time.monotonic() + timeout
            last = None
            while time.monotonic() < deadline:
                try:
                    last = check()
                    if last:
                        return last
                except (urllib.error.URLError, ValueError) as exc:
                    last = repr(exc)
                if proc.poll() is not None:
                    raise AssertionError('CPA exited: ' + label)
                time.sleep(.1)
            raise AssertionError(label + ': ' + repr(last))

        def ready(expected_interval=None):
            # A config reload can replace the plugin between status requests.
            snapshot = status()
            accounts = snapshot.get('accounts') or {}
            return (len(accounts) == 4 and all(a.get('quota') for a in accounts.values())
                    and (expected_interval is None or snapshot.get('poll_interval') == expected_interval))

        generation = 0

        def configure():
            nonlocal generation
            generation += 1
            interval = '2m' if generation % 2 else '1m'
            api(BASE + '/config', {'poll_interval': interval}, 'PATCH')
            wait(lambda: ready(interval + '0s'), 'quota refresh')

        def chat(stream=False):
            raw = api('/v1/chat/completions', {'model': MODEL, 'messages': [{'role':'user','content':'Synthetic chat check'}], 'stream':stream}, management=False)
            if stream: return raw.decode()
            result=json.loads(raw); return result['choices'][0]['message']['content']

        def rss():
            lines=Path(f'/proc/{proc.pid}/status').read_text().splitlines()
            return int(next(l.split()[1] for l in lines if l.startswith('VmRSS:')))

        def message(stream=False):
            try:
                raw = api('/v1/responses', {'model': MODEL, 'input': 'Synthetic routing check', 'stream': stream}, management=False)
            except urllib.error.HTTPError as exc:
                print('REQUEST FAILURE', exc.code, exc.read().decode(), file=sys.stderr)
                raise
            return raw.decode() if stream else json.loads(raw)['output'][0]['content'][0]['text']

        try:
            wait(ready, 'startup')
            wait(lambda: any(m['id'] == MODEL for m in json.loads(api('/v1/models', management=False))['data']), 'model registration')
            if args.routing_strategy:
                plugins = json.loads(api('/v0/management/plugins'))['plugins']
                fields = next(p['config_fields'] for p in plugins if p['id'] == 'quota-first-router')
                field = next(f for f in fields if f['name'] == 'routing_strategy')
                assert field['type'] == 'enum' and field['default'] == 'smart', field
                assert field['enum_values'] == ['smart', 'earliest_reset'], field
                check_smart(status())
                for strategy in ('earliest_reset', 'smart'):
                    api(BASE + '/config', {'routing_strategy': strategy}, 'PATCH')
                    wait(lambda: ready() and status()['routing_mode'] == strategy, 'strategy change')
                    for endpoint in ('/status', '/monitor'):
                        view = json.loads(api(BASE + endpoint))
                        assert view['routing_mode'] == view['selection_policy'] == strategy, (strategy, endpoint)
                    assert message() == 'b-sooner', strategy
                assert not errors, errors
                print('PASS routing strategy: enum, default, earliest_reset and smart picks and diagnostics', flush=True)
                return
            if args.combo_library:
                from combo_history_fixture import run_combo_history
                run_combo_history(api, wait, messages, upstream_requests, errors, fallback_server)
                return
            if args.manual_priority:
                run_manual_priority(api, status, wait, configure, manual_resets, failures, messages, upstream_requests, errors)
                return
            if args.early_recovery:
                b, a, fallback = 'b-sooner', 'a-later', 'c-third'
                deadline = time.monotonic() + 280

                def normal(account, text):
                    raw = api('/v1/responses', {'model': recovery_models[account], 'input': text}, management=False)
                    return json.loads(raw)['output'][0]['content'][0]['text']

                def cooldowns(account):
                    files = json.loads(api('/v0/management/auth-files'))['files']
                    return next(f['cooldowns'] for f in files if f['name'] == account + '.json')

                def weekly_block(account):
                    return any(d['scope'] == 'credential' and d['reason'] == 'credential_quota'
                               and d['remaining_seconds'] > 2 * 86400 for d in cooldowns(account))

                def observe(label, check):
                    rows = {}
                    def matches():
                        nonlocal rows
                        rows = {r['id'].removesuffix('.json'): r for r in json.loads(api(BASE + '/monitor'))['accounts']}
                        return recovery_models.keys() <= rows.keys() and check(rows)
                    try:
                        wait(matches, label, timeout=deadline - time.monotonic())
                    except AssertionError:
                        print('RECOVERY FIXTURE', rows, messages, quota_calls, errors, flush=True)
                        raise

                # Neither an operator pin nor a manual reset: both errors must
                # originate in real scheduler picks, and CPA retries C normally.
                wait(lambda: set(recovery_models.values()) <= {m['id'] for m in json.loads(api('/v1/models', management=False))['data']},
                     'both recovery models registered')
                failures.update(recovery_models)
                weekly.update(recovery_models)
                for account in recovery_models:
                    assert normal(account, 'QFR_WEEKLY_LIMIT') == fallback, messages
                    assert weekly_block(account), cooldowns(account)
                initial = [b, fallback, a, fallback]
                assert messages == initial, messages
                observe('weekly exhaustion and CPA cooldown', lambda rows: all(
                    rows[k].get('routing_status') == 'cooldown' and rows[k]['availability'] == 'exhausted'
                    and rows[k]['quota']['seven_day']['utilization'] == 100 for k in recovery_models))
                # Only the provider's quota changes. A will still reject its
                # next request, so its apparent recovery must not stick.
                failures.remove(b)
                weekly.clear()
                activated.update(dict.fromkeys(recovery_models, True))
                observe('normal requests armed after early refill', lambda rows: all(
                    rows[k].get('routing_status') == 'trial_ready' and rows[k]['availability'] == 'ready'
                    and rows[k]['quota']['seven_day']['utilization'] == 0
                    and not rows[k].get('warmup_status') for k in recovery_models))
                assert messages == initial and not errors, (messages, errors)
                with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
                    trial = pool.submit(normal, b, 'QFR_HOLD_TRIAL')
                    try:
                        assert normal_started.wait(5), ('B did not win the normal pick', messages)
                        assert normal(b, 'QFR_CONCURRENT') == fallback, messages
                        assert not trial.done() and messages == initial + [b, fallback], messages
                    finally:
                        normal_release.set()
                    assert trial.result(timeout=5) == b
                wait(lambda: not cooldowns(b), 'successful B trial removed cooldown', timeout=5)
                assert normal(b, 'QFR_AFTER_SUCCESS') == b, messages
                assert normal(a, 'QFR_FALSE_RECOVERY') == fallback, messages
                assert weekly_block(a), cooldowns(a)
                assert normal(a, 'QFR_AFTER_REFUSAL') == fallback, messages
                expected = initial + [b, fallback, b, a, fallback, fallback]
                assert messages == expected, messages
                prompts = ['QFR_WEEKLY_LIMIT'] * 4 + ['QFR_HOLD_TRIAL', 'QFR_CONCURRENT', 'QFR_AFTER_SUCCESS',
                                                    'QFR_FALSE_RECOVERY', 'QFR_FALSE_RECOVERY', 'QFR_AFTER_REFUSAL']
                assert all(p in json.dumps(req['input']) for p, req in zip(prompts, upstream_requests, strict=True)), upstream_requests
                assert not reset_calls and reset_bank[b] == 1 and not errors, (reset_calls, errors)
                print('PASS early recovery: weekly cooldown, quota-only refill, one normal B trial with concurrent '
                      'fallback, normal B reuse, second trial 429 and fallback, no reset or extra inference', flush=True)
                return
            if args.reset_credits:
                row = lambda: next(a for a in json.loads(api(BASE + '/monitor'))['accounts'] if a['id'] == 'b-sooner.json')
                a = row()
                assert a['can_check_resets'] and a['quota']['reset_credits_available'] == 1, a
                def cpa_row(name):
                    return next(f for f in json.loads(api('/v0/management/auth-files'))['files'] if f['name'] == name)
                failures.update({'b-sooner', 'c-third'})
                exhausted.update({'b-sooner', 'c-third'})
                for _ in range(4):
                    try:
                        api('/v1/responses', {'model': MODEL, 'input': 'Synthetic quota cooldown'}, management=False)
                    except urllib.error.HTTPError as exc:
                        assert exc.code == 429, exc.code
                quota_cooldown = lambda name: any(c['scope'] == 'credential' and c['reason'] == 'credential_quota' for c in cpa_row(name)['cooldowns'])
                wait(lambda: quota_cooldown('b-sooner.json') and quota_cooldown('c-third.json'), 'synthetic CPA quota cooldowns')
                failures.clear()
                wait(lambda: row()['availability'] == 'exhausted', 'exhausted quota before reset', 70)
                a = row()
                observed_ms = int(datetime.datetime.fromisoformat(a['quota']['read_at']).timestamp() * 1000)
                check_path = f"{BASE}/reset-credits?auth_index={a['auth_index']}&observed_at={observed_ms}"
                try:
                    api(check_path, management=False)
                    raise AssertionError('Client key could access reset credits')
                except urllib.error.HTTPError as exc:
                    assert exc.code in (401, 403), exc.code
                before_messages = len(messages)
                checked = json.loads(api(check_path))
                assert checked['code'] == 'ready' and checked['available_count'] == 1 and reset_calls == [] and len(messages) == before_messages, checked
                assert [c['status'] for c in checked['credits']] == ['available', 'redeemed'], checked
                assert [c['expires_at'] for c in checked['credits']] == ['2099-01-01T00:00:00Z', '2020-01-01T00:00:00Z'], checked
                assert [c.get('use_next', False) for c in checked['credits']] == [True, False], checked
                assert 'fixture-credit' not in json.dumps(checked) and 'fixture-used' not in json.dumps(checked)
                before = len(quota_calls)
                result = json.loads(api(BASE + '/reset-credits', {'ticket': checked['ticket']}))
                assert result['code'] == 'reset', result
                wait(lambda: row()['quota']['reset_credits_available'] == 0, 'updated reset count')
                assert quota_calls[before:] == ['b-sooner'], quota_calls[before:]
                pending = row()
                assert pending['availability'] == 'exhausted' and pending['reset_checking'] and not pending.get('can_check_resets'), pending
                assert quota_cooldown('b-sooner.json'), 'cleared hold before quota returned'
                exhausted.discard('b-sooner')
                wait(lambda: row()['availability'] == 'ready', 'delayed reset quota', 12)
                assert not row().get('reset_checking') and quota_calls[before:] == ['b-sooner', 'b-sooner'], quota_calls[before:]
                wait(lambda: cpa_row('b-sooner.json')['cooldowns'] == [], 'cleared reset account cooldown')
                assert quota_cooldown('c-third.json'), 'cleared another account cooldown'
                try:
                    api(BASE + '/reset-credits', {'ticket': checked['ticket']})
                    raise AssertionError('Duplicate reset ticket was accepted')
                except urllib.error.HTTPError as exc:
                    assert exc.code == 409 and json.loads(exc.read())['code'] == 'check_again'
                assert reset_calls == ['b-sooner'] and not errors, (reset_calls, errors)
                assert len(messages) == before_messages, 'reset sent inference'
                assert message() == 'b-sooner', 'reset account did not resume normal routing'
                print('PASS reset credits: authenticated exact-account read and redeem, one POST, targeted quota refresh, exact CPA cooldown recovery, and normal routing', flush=True)
                return
            if warmup_e2e:
                def view():
                    return json.loads(api(BASE + '/monitor'))
                def outcome():
                    return {r['id']: r.get('warmup_status') for r in view()['accounts']}
                def claims():
                    # Active timers share the journal but are not claims.
                    return {k: r['claim'] for k, r in json.loads(journal.read_bytes()).items() if r.get('claim')}
                expected_keys = {member_keys[a] for a in targets}
                assert not view().get('warmup_error'), view().get('warmup_error')
                if priority:
                    def b_row():
                        return next(r for r in view()['accounts'] if r['id'] == 'b-sooner.json')

                    def open_stream(text, model):
                        request = urllib.request.Request('http://127.0.0.1:18318/v1/responses',
                            data=json.dumps({'model': model, 'input': text, 'stream': True}).encode(),
                            headers={'Authorization': 'Bearer synthetic-client-key', 'Content-Type': 'application/json'})
                        return opener.open(request, timeout=5)

                    def send_normal(text, model=MODEL, timeout=5):
                        raw = api('/v1/responses', {'model': model, 'input': text}, management=False, timeout=timeout)
                        return json.loads(raw)['output'][0]['content'][0]['text']

                    def stream_event(response, kind):
                        for line in response:
                            if line.startswith(b'data:') and line[5:].lstrip().startswith(b'{'):
                                event = json.loads(line[5:])
                                if event.get('type') == kind:
                                    return event
                        raise AssertionError('normal stream missing ' + kind)

                    def in_flight():
                        activity = json.loads(api('/v8/management/observability/requests/in-flight', timeout=1))
                        return activity['in_flight']

                    first = wait(lambda: (row := b_row()).get('quota', {}).get('five_hour') and row,
                                 'idle B quota after CPA model registration')
                    assert first['quota']['five_hour']['utilization'] == 0 and not first.get('five_hour_idle'), first
                    assert not probe_started.is_set(), 'B tried warmup before two spaced idle readings'
                    try:
                        with open_stream('QFR_PRIORITY_STREAM_B', MODEL) as stream_b:
                            assert stream_event(stream_b, 'response.output_text.delta')['delta'] == 'b-sooner'
                            with open_stream('QFR_PRIORITY_STREAM_A', PRIORITY_OTHER_MODEL) as stream_a:
                                assert stream_event(stream_a, 'response.output_text.delta')['delta'] == 'a-later'
                                wait(lambda: b_row().get('warmup_status') == 'traffic_in_flight',
                                     'B deferred while its normal stream was in flight', timeout=82)
                                second = b_row()
                                assert second['five_hour_idle'] and second['availability'] == 'ready', second
                                assert second['quota']['read_at'] != first['quota']['read_at'] and quota_calls.count('b-sooner') >= 2, quota_calls
                                assert in_flight() == 2 and messages == ['b-sooner', 'a-later'], messages
                                assert not probe_started.is_set() and not claims(), 'B claimed during its own stream'

                                normal_release.set()
                                assert stream_event(stream_b, 'response.completed')['response']['status'] == 'completed'
                                assert probe_started.wait(8), 'B could not warm up while A was still streaming'
                                assert messages == ['b-sooner', 'a-later', 'b-sooner'], messages
                                assert in_flight() == 1 and not priority_a_release.is_set(), 'A was no longer streaming'
                                assert set(claims()) == expected_keys, 'missing B warmup claim'

                                # Only B serves MODEL. Wait until CPA counts the new request,
                                # then make sure it has not called any provider while B is held.
                                with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
                                    started = time.monotonic()
                                    queued = pool.submit(send_normal, 'QFR_WAIT_FOR_WARMUP')
                                    wait(lambda: in_flight() == 2, 'B-only request entered CPA', timeout=1)
                                    assert not priority_b_upstream.wait(.2) and not queued.done(), 'B request did not wait for warmup'
                                    assert not priority_probe_disconnected.is_set(), 'warmup was no longer held'
                                    assert time.monotonic() < priority_probe_arrived + PRIORITY_LEASE_SECONDS, 'missed lease overlap'
                                    assert messages == ['b-sooner', 'a-later', 'b-sooner'], messages

                                    assert send_normal('QFR_OTHER_ACCOUNT_DURING_LEASE', PRIORITY_OTHER_MODEL, timeout=1) == 'a-later'
                                    assert not priority_b_upstream.is_set() and not priority_probe_disconnected.is_set(), 'A waited for B warmup'
                                    assert queued.result(timeout=max(0, started + 5 - time.monotonic())) == 'b-sooner'
                                assert priority_b_upstream.is_set() and priority_probe_disconnected.wait(1), 'router did not cancel the held warmup'
                                # These sockets are observed by separate fixture threads. Allow
                                # a small ordering margin; unit tests cover exact lease expiry.
                                assert priority_b_arrived >= priority_probe_closed - .2, 'B reached upstream before warmup ended'
                                added = priority_b_arrived - started
                                assert added <= PRIORITY_LEASE_SECONDS + .25, f'B waited {added:.3f}s before reaching the fixture'
                                print(f'B reached fake upstream after {added:.3f}s (including local request setup)', flush=True)
                                assert not priority_probe_replied.is_set() and not errors, errors
                                assert messages == ['b-sooner', 'a-later', 'b-sooner', 'a-later', 'b-sooner'], messages
                                priority_a_release.set()
                                assert stream_event(stream_a, 'response.completed')['response']['status'] == 'completed'
                    finally:
                        normal_release.set()
                        priority_a_release.set()
                        probe_release.set()
                    print('PASS warmup priority: B defers during its own stream and warms while A stays active; '
                          'B-only traffic waits without going upstream, then succeeds after the probe is canceled; '
                          'A remains available throughout', flush=True)
                    return
                assert all((r['quota']['five_hour']['utilization'] == 0) == already_idle for r in view()['accounts']), 'fixture must start in the requested window state'
                assert not any(r.get('five_hour_idle') for r in view()['accounts']), 'one observation did not prove idle'
                calls = len(quota_calls)
                for _ in range(8): view()
                assert len(quota_calls) == calls and messages == [], 'monitor triggered upstream work'
                if upgrade:
                    def both_held():
                        results = outcome()
                        return all(results.get(a + '.json') == 'already_attempted' for a in targets)
                    wait(both_held, 'saved member claims held after upgrade', timeout=100)
                    assert messages == [], 'saved claims did not block a repeat warmup'
                    assert message() in targets, 'normal routing failed with saved claims'
                    assert len(messages) == 1, messages
                    assert json.loads(journal.read_bytes()) == saved
                    assert not view().get('warmup_error')
                    print('PASS warmup upgrade: saved journal blocked repeat warmups for both members and allowed normal routing', flush=True)
                    return
                try:
                    wait(lambda: len(messages) >= len(targets), 'warmup through two idle reads', timeout=255)
                except AssertionError:
                    print('WARMUP FIXTURE', outcome(), 'paused:', view().get('warmup_error'), 'quota calls:', len(quota_calls), flush=True)
                    raise
                assert sorted(messages) == sorted(targets), (messages, outcome())
                assert all(req['model'] == MODEL for req in upstream_requests), 'warmup did not use its default model'
                if safe_failure:
                    list_path = '/v0/management/auth-files'
                    row = lambda: next(a for a in json.loads(api(list_path))['files'] if a['name'] == 'b-sooner.json')
                    before = row()
                    with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
                        try:
                            assert probe_started.wait(2), 'probe not in flight'
                            normal = pool.submit(message)
                            wait(lambda: json.loads(api('/v8/management/observability/requests/in-flight'))['in_flight'] == 1,
                                 'normal request entered CPA', timeout=1)
                            assert not normal.done() and messages == ['b-sooner'], 'normal request did not wait on the warming account'
                        finally:
                            probe_release.set()
                        assert normal.result(timeout=3) == 'b-sooner'
                    wait(lambda: outcome().get('b-sooner.json') == 'refused', 'warmup refusal')
                    after = row()
                    for key in ('status', 'cooldowns', 'disabled', 'unavailable', 'priority'):
                        assert before.get(key) == after.get(key), (key, before.get(key), after.get(key))
                    assert message() == 'b-sooner'
                    assert messages == ['b-sooner'] * 3, messages
                    print('PASS warmup isolation: real pinned 429 did not alter CPA health or the concurrent and subsequent user requests', flush=True)
                    return
                def targets_in(*states):
                    latest = outcome()
                    return all(latest.get(a + '.json') in states for a in targets)
                wait(lambda: targets_in('sent', 'confirmed'), 'warmup completed')
                exhausted_targets = set(accounts) - targets - free_plans
                assert all(outcome().get(x + '.json') == 'quota_blocked' for x in exhausted_targets), outcome()
                state = claims()
                assert set(state) == expected_keys, state
                # A sample in the reset grace starts a new idle marker. A later
                # sample can use the confirmed boundary itself. Neither may
                # predate the reset or be newer than the actual send.
                for record in json.loads(journal.read_bytes()).values():
                    if 'claim' in record:
                        assert fixture_reset <= record['claim'] <= record['attempted_at'] <= int(time.time()), record
                        if already_idle:
                            assert record['claim'] > fixture_reset, record
                wait(lambda: targets_in('confirmed'), 'two stable post-warmup observations', timeout=220)
                rows = {r['id']: r for r in view()['accounts']}
                assert all(rows[x + '.json']['quota']['plan_type'] == 'team' and not rows[x + '.json'].get('five_hour_idle') for x in targets)
                free = rows['d-backup.json']
                assert free.get('free_plan_excluded') and free['availability'] == 'ready' and not free.get('warmup_status'), free
                assert all(rows[x + '.json'].get('five_hour_idle') for x in set(accounts) - targets), rows.keys()
                assert sorted(messages) == sorted(targets), messages
                api(BASE + '/config', {'warmup_after_reset':False}, 'PATCH')
                wait(lambda: not any(outcome().values()), 'warmup disabled and status cleared')
                assert sorted(messages) == sorted(targets), messages
                scenario = 'corrected saved timer' if correction else 'two members of one Team workspace' if member_pair else 'one already-idle Team member'
                print(f'PASS warmup: {scenario}, one uncapped request and durable claim per member, no reported balance, exhausted and Free skipped, confirmed timers', flush=True)
                return
            if args.warmup_probe == 'verify':
                target = next(r for r in json.loads(api('/v8/management/credentials'))['files'] if r['name'] == 'b-sooner.json')
                verify_path = '/v8/management/credentials/verify'
                payload = {'name': target['name'], 'auth_index': target['auth_index'], 'model': MODEL}
                verified = json.loads(api(verify_path, payload))
                assert verified['verified'] and messages == ['b-sooner']
                connection = http.client.HTTPConnection('127.0.0.1', 18318, timeout=1)
                try:
                    connection.request('POST', verify_path, json.dumps(payload), {'Authorization': 'Bearer synthetic-management-key', 'Content-Type': 'application/json'})
                    assert probe_started.wait(3), 'verify never reached the stalled synthetic upstream'
                    try:
                        connection.getresponse()
                        raise AssertionError('stalled verification returned unexpectedly')
                    except TimeoutError:
                        pass
                finally:
                    connection.close()
                assert probe_disconnected.wait(3), 'provider connection did not cancel after caller disconnected'
                assert messages == ['b-sooner', 'b-sooner'], messages
                print('PASS pinned verify completion, no fallback, cancellation before headers', flush=True)
                return
            if args.warmup_probe:
                run_warmup_probe(args.warmup_probe, args.probe_lifecycle, root, api, status, wait, messages, probe_started, probe_release)
                return
            # Native resource menu and protected JSON must remain separate.
            for path in [BASE + '/status', BASE + '/monitor']:
                try:
                    opener.open('http://127.0.0.1:18318' + path)
                    raise AssertionError('unauthenticated diagnostics allowed')
                except urllib.error.HTTPError as exc:
                    assert exc.code == 401
            resource = '/v0/resource/plugins/' + PLUGIN + '/monitor'
            response = opener.open('http://127.0.0.1:18318' + resource)
            assert response.headers.get('Cache-Control')=='no-store' and response.headers.get('X-Content-Type-Options')=='nosniff'
            assert "frame-ancestors 'self'" in response.headers.get('Content-Security-Policy','')
            shell = response.read().decode()
            assert 'Routing monitor' in shell and 'synthetic-client-key' not in shell and 'a-later.json' not in shell
            listing = json.loads(api('/v0/management/plugins'))
            registered = next(p for p in listing['plugins'] if p['id'] == PLUGIN)
            assert any(menu['path'] == resource for menu in registered['menus']), registered
            assert [f['name'] for f in registered['config_fields']] == ['routing_strategy', 'warmup_after_reset'], registered
            check_smart(status())
            before_monitor = len(quota_calls), len(upstream_requests), status()['picks']
            for _ in range(10):
                monitor = json.loads(api(BASE + '/monitor'))
                check_smart(monitor)
                assert monitor['version'] and len(monitor['accounts']) == 4
            assert before_monitor == (len(quota_calls), len(upstream_requests), status()['picks']), 'monitor GET triggered polling, inference or selection'
            for method,path in [('POST',resource),('POST',BASE+'/monitor')]:
                try:api(path,{},method);raise AssertionError('Invalid method accepted')
                except urllib.error.HTTPError as exc:assert exc.code in (404,405)
            epoch=monitor['history']['epoch']
            try:
                api(BASE+'/history',management=False)
                raise AssertionError('Client key could access routing history')
            except urllib.error.HTTPError as exc:
                assert exc.code in (401,403)
            if os.environ.get('QFR_UI_FIXTURE') == '1':
                free_plans.add('d-backup')
                exhausted.add('c-third')
                configure()
                assert message() == 'b-sooner'
                print('UI_FIXTURE_READY', flush=True)
                stopped = threading.Event()
                signal.signal(signal.SIGTERM, lambda *_: stopped.set())
                stopped.wait()
                return
            # Management routes must retain host authentication.
            try:
                opener.open('http://127.0.0.1:18318' + BASE + '/status')
                raise AssertionError('unauthenticated status allowed')
            except urllib.error.HTTPError as exc:
                assert exc.code == 401
            assert message() == 'b-sooner', 'enabled router did not select by quota without mode settings'
            assert status()['last_decision']['auth_id'] == 'b-sooner.json'
            assert len(status()['last_decision']['candidates']) == 4, 'not all priorities offered'
            assert status()['last_decision']['reason'] == 'smart_reset'
            comparison = status()['last_decision']['comparison']
            assert comparison['selected']['auth_id'] == 'b-sooner.json' and comparison['basis'] == 'deadline', comparison
            assert comparison['alternative']['auth_id'] == 'c-third.json', comparison
            assert json.loads(api(BASE + '/monitor'))['history']['decisions'][0]['decision']['comparison'] == comparison
            wait(lambda: json.loads(api(BASE+'/history'))['summary']['completed'] >= 1, 'execution history')
            archive = json.loads(api(BASE+'/history'))
            event = next(x for x in archive['events'] if x['kind']=='pick')
            assert archive['accounts'][event['account']]=='b-sooner.json' and event['reason']=='deadline', event
            accounts['d-backup'][1] = 10
            configure()
            assert json.loads(api(BASE+'/monitor'))['history']['epoch'] != epoch, 'History epoch did not reset'
            assert message() == 'd-backup', 'earliest five-hour reset must win across priorities'
            accounts['d-backup'][1] = 180
            backup_weekly_seconds = 600
            configure()
            assert message() == 'd-backup', 'earliest weekly reset must win across priorities'
            decision = status()['last_decision']
            assert decision['reason'] == 'smart_reset' and decision['auth_id'] == 'd-backup.json', decision
            exhausted.add('d-backup')
            configure()
            assert message() == 'b-sooner', 'five-hour exhaustion did not block weekly winner'
            exhausted.remove('d-backup')
            backup_weekly_seconds = 28800
            configure()
            assert message() == 'b-sooner', 'later weekly reset displaced an earlier five-hour deadline'
            # Explicit operator pinning wins over plugin ordering.
            verify = json.loads(api('/v8/management/credentials/verify', {'name': 'a-later.json', 'model': MODEL}))
            assert verify['verified'], verify
            assert messages[-1] == 'a-later', 'plugin overrode credential pin'

            free_plans.add('b-sooner')
            configure()
            assert message() == 'c-third', 'Free account won reset ranking'
            last = status()['last_decision']
            assert {n['auth_id']: n['reason'] for n in last['candidates']}['b-sooner.json'] == 'free_plan_excluded'
            verify = json.loads(api('/v8/management/credentials/verify', {'name': 'b-sooner.json', 'model': MODEL}))
            assert verify['verified'] and messages[-1] == 'b-sooner', 'explicit Free pin must still work'
            exhausted.update(('a-later', 'c-third', 'd-backup'))
            for only_free in (False, True):
                if only_free:
                    free_plans.update(accounts)
                    exhausted.clear()
                configure()
                before_free = len(messages)
                try:
                    api('/v1/responses', {'model': MODEL, 'input': 'Synthetic no-Free-fallback check'}, management=False)
                    raise AssertionError('automatic request unexpectedly used Free')
                except urllib.error.HTTPError as exc:
                    assert exc.code in (429, 503), exc.read()
                assert len(messages) == before_free, 'Free or exhausted account reached upstream'
            free_plans.clear()
            configure()
            assert message() == 'b-sooner', 'fresh paid plan did not restore normal selection'
            print('PASS Free policy: paid order, explicit pin, no fallback with exhausted or only-Free roster, paid update recovery', flush=True)

            api('/v0/management/auth-files/status', {'name': 'b-sooner.json', 'disabled': True}, 'PATCH')
            wait(lambda: message() == 'c-third', 'disabled account host filter')
            api('/v0/management/auth-files/status', {'name': 'b-sooner.json', 'disabled': False}, 'PATCH')
            # The watcher may remove the disabled row from the plugin cache.
            # Allow one 30-second roster reconciliation plus host settling time.
            wait(lambda: message() == 'b-sooner', 'reenabled account', timeout=45)
            # Model exclusions must be applied by the host before selection.
            bfile = auths / 'b-sooner.json'
            bstored = json.loads(bfile.read_text())
            bfile.write_text(json.dumps(dict(bstored, excluded_models=[MODEL])))
            wait(lambda: message() == 'c-third', 'model eligibility filter')
            bfile.write_text(json.dumps(bstored))
            wait(lambda: message() == 'b-sooner', 'model eligibility restored')
            assert chat() == 'b-sooner', 'chat completion routing'
            assert 'b-sooner' in chat(True), 'chat streaming routing'
            before = len(quota_calls)
            assert message() == 'b-sooner', 'active reset ranking'
            assert 'b-sooner' in message(True), 'streaming'
            with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
                assert list(pool.map(lambda _: message(), range(24))) == ['b-sooner'] * 24
            assert len(quota_calls) == before, 'quota fetched in request path'
            soak_seconds = int(os.environ.get('SOAK_SECONDS', '0'))
            end, soak_requests = time.monotonic() + soak_seconds, 0
            with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
                while time.monotonic() < end:
                    replies=list(pool.map(lambda i: chat(i%2==0) if i%3==0 else message(i%2==0), range(8)))
                    assert all(any(account in r for account in accounts) for r in replies), 'soak selected unknown account'
                    if not all('b-sooner' in r for r in replies):
                        print('SOAK fallback observation', json.dumps(status()), flush=True)
                    raw_monitor=api(BASE + '/monitor')
                    assert len(raw_monitor)<=8*1024*1024,'Monitor response exceeds cap'
                    monitor = json.loads(raw_monitor)
                    assert not monitor['worker_failed'], 'worker failed during soak'
                    assert len(monitor['history']['decisions']) <= 200 and len(monitor['history']['incidents']) <= 200
                    rss_samples.append(rss())
                    soak_requests += 8
                    time.sleep(.2)
            if soak_seconds:
                assert len(quota_calls) > before, 'background polling did not occur during soak'
                assert max(rss_samples) < 512*1024, 'RSS exceeded 512MiB budget'
                assert max(rss_samples[-min(100,len(rss_samples)):])-min(rss_samples[:min(100,len(rss_samples))]) < 128*1024, 'RSS growth exceeded 128MiB'
                assert monitor['history']['decision_evictions'] > 0, 'decision history did not roll over'
                print(f'PASS monitor rollover {monitor["history"]["decision_evictions"]} evicted decisions')
                print(f'PASS soak: {soak_requests} mixed protocol/stream requests in {soak_seconds} seconds; background polling continued; RSS KiB min={min(rss_samples)} max={max(rss_samples)} final={rss_samples[-1]}')
            exhausted.add('b-sooner')
            configure()
            assert message() == 'c-third', 'earliest usable deadline after exhaustion'
            weekly.add('c-third')
            exhausted.add('a-later')
            configure()
            assert message() == 'd-backup', 'last usable account not selected'
            exhausted.add('d-backup')
            configure()
            count = len(messages)
            picks_before = status()['picks']
            try:
                message()
                raise AssertionError('all exhausted succeeded')
            except urllib.error.HTTPError as exc:
                assert exc.code in (429, 503), exc.read()
            assert len(messages) == count, 'known-empty account reached upstream'
            assert status()['picks'] == picks_before + 1, 'repeated selection on exhausted roster'
            exhausted.clear()
            weekly.clear()
            configure()
            assert message() == 'b-sooner', 'earliest deadline recovery'
            accounts['b-sooner'][1] = 240
            configure()
            assert message() == 'c-third', 'reset rollover'
            quota_error = True
            api(BASE + '/config', {'poll_interval': '3m'}, 'PATCH')
            wait(lambda: all(s.get('last_error') == 'quota_http_503' for s in status()['accounts'].values()), 'quota error')
            assert message() == 'a-later', 'unknown quota did not delegate to CPA fill-first'
            assert status()['last_decision']['reason'] == 'quota_unknown_delegate'
            quota_error = False
            accounts['b-sooner'][1] = 20
            configure()
            api('/v0/management/plugins/test-scheduler/enabled', {'enabled': True}, 'PATCH')
            wait(lambda: message() == 'a-later', 'higher-priority competing scheduler')
            api('/v0/management/plugins/test-scheduler/enabled', {'enabled': False}, 'PATCH')
            wait(lambda: message() == 'b-sooner', 'scheduler competition rollback')
            # CPA must preserve tool definitions/outputs; the scheduler only
            # chooses credentials, never rewrites the protocol payload.
            raw = api('/v1/responses', {'model':MODEL, 'input':[
                {'type':'function_call','call_id':'synthetic-call','name':'echo','arguments':'{}'},
                {'type':'function_call_output','call_id':'synthetic-call','output':'OK'}],
                'tools':[{'type':'function','name':'echo','parameters':{'type':'object','properties':{}}}],
                'stream':False}, management=False)
            assert json.loads(raw)['status']=='completed'
            assert upstream_requests[-1]['tools'][0]['name']=='echo'
            assert any(item.get('type')=='function_call_output' for item in upstream_requests[-1]['input'])
            conn=http.client.HTTPConnection('127.0.0.1',18318,timeout=5)
            conn.request('POST','/v1/responses',json.dumps({'model':MODEL,'input':'QFR_CANCEL','stream':True}),
                         {'Authorization':'Bearer synthetic-client-key','Content-Type':'application/json'})
            assert cancellation_started.wait(5), 'cancel request did not reach fixture'
            conn.close()
            assert message()=='b-sooner', 'client cancellation harmed subsequent routing'
            for code in [500, 502, 503, 429, 401]:
                failure_status=code
                failures.add('b-sooner')
                assert message() == 'c-third', f'upstream {code} did not retry next account'
                failures.clear()
                if code == 401:
                    print('PASS 401 failover; CPA retains unauthorized state after verification, no automatic recovery claimed')
                    break
                # Explicit operator verification releases the synthetic failed account
                # and proves recovery without waiting for provider-sized cooldowns.
                verified=json.loads(api('/v8/management/credentials/verify', {'name':'b-sooner.json','model':MODEL}))
                assert verified['verified'], verified
                configure()
                wait(lambda: message() == 'b-sooner', f'upstream {code} recovery', timeout=75)
            api(BASE + '/enabled', {'enabled': False}, 'PATCH')
            wait(lambda: message() == 'a-later', 'disable restores CPA fill-first')
            assert next(p for p in json.loads(api('/v0/management/plugins'))['plugins'] if p['id'] == PLUGIN)['effective_enabled'] is False
            api(BASE + '/config', {'mode': 'shadow'}, 'PATCH')
            api(BASE + '/enabled', {'enabled': True}, 'PATCH')
            assert message() == 'a-later', 'unmigrated shadow configuration started routing'
            api(BASE + '/config', {'mode': None, 'enabled': False}, 'PATCH')
            assert 'mode' not in json.loads(api(BASE + '/config'))
            assert message() == 'a-later', 'disabled migration started routing'
            api(BASE + '/enabled', {'enabled': True}, 'PATCH')
            wait(ready, 'reenable starts quota polling')
            assert message() == 'c-third', 'reenable did not select next usable account after synthetic 401'
            for account, (priority, _) in accounts.items():
                stored = json.loads((auths / (account + '.json')).read_text())
                assert stored['priority'] == priority and not stored['disabled'], 'credentials changed'
            assert not errors, errors
            log.flush()
            log.seek(0)
            logs = log.read()
            assert 'synthetic-a-later' not in logs, 'credential leaked'
            print('PASS CPA integration: authenticated status, enabled routing, smart deadlines across priorities, streaming, '
                  '24 concurrent requests, no request-path polling, five-hour/weekly exhaustion, '
                  'last usable account, all-empty no upstream, recovery, rollover, unknown quota fallback, '
                  '500/502/503/429/401 failover, tool payloads, client cancellation, pinning, model eligibility, disable/reenable filtering, competing scheduler precedence, '
                  'disable rollback, priorities preserved, no token logging.')
            print('CPA SHA256:', hashlib.sha256(Path(args.cpa).read_bytes()).hexdigest())
        except BaseException:
            log.flush()
            log.seek(0)
            print(log.read(), file=sys.stderr)
            raise
        finally:
            if args.native_isolated:
                proxy.shutdown()
                proxy.server_close()
            if args.combo_library:
                fallback_server.shutdown()
                fallback_server.server_close()
            proc.send_signal(signal.SIGTERM)
            try:
                proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise AssertionError('host shutdown timeout')
            log.close()
            server.shutdown()


if __name__ == '__main__':
    main()
