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


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--cpa', required=True)
    parser.add_argument('--library', required=True)
    parser.add_argument('--warmup-probe', choices=['execute', 'execute_stream', 'verify', 'feature', 'idle-feature', 'safe-failure', 'upgrade', 'timer-correction'], help='Test warmup transport feasibility only')
    parser.add_argument('--probe-lifecycle', choices=['disable', 'reconfigure'], default='disable')
    parser.add_argument('--reset-credits', action='store_true', help='Test manual reset credits using only the synthetic provider')
    args = parser.parse_args()
    if os.environ.get('QFR_ISOLATED') != '1':
        root = Path(__file__).resolve().parents[1]
        ui_fixture = os.environ.get('QFR_UI_FIXTURE') == '1' and not args.warmup_probe
        network = ['--network', 'bridge', '-p', '127.0.0.1:18319:18318', '-p', '127.0.0.1:18444:443'] if ui_fixture else ['--network', 'none']
        subprocess.run(['docker', 'run', '--rm', *network,
                        '-e', 'QFR_UI_FIXTURE=' + ('1' if ui_fixture else '0'),
                        '--add-host', 'chatgpt.com:127.0.0.1',
                        '-e', 'QFR_ISOLATED=1', '-e', 'SOAK_SECONDS=' + os.environ.get('SOAK_SECONDS', '0'),
                        '-v', f'{root}:/project:ro',
                        '-v', f'{Path(args.cpa).resolve()}:/cpa:ro',
                        '-w', '/project', IMAGE, 'python3', 'tests/host_integration.py',
                        '--cpa', '/cpa', '--library', '/project/' + str(Path(args.library)),
                        *(['--warmup-probe', args.warmup_probe, '--probe-lifecycle', args.probe_lifecycle]
                          if args.warmup_probe else []), *(['--reset-credits'] if args.reset_credits else [])], check=True)
        return
    accounts = {'a-later': [20, 120], 'b-sooner': [20, 20], 'c-third': [20, 60], 'd-backup': [10, 10]}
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
    warmup_e2e = upgrade or correction or args.warmup_probe in ('feature', 'idle-feature', 'safe-failure')
    safe_failure = args.warmup_probe == 'safe-failure'
    already_idle = upgrade or correction or args.warmup_probe in ('idle-feature', 'safe-failure')
    member_pair = upgrade or args.warmup_probe == 'feature'
    targets = {'a-later', 'b-sooner'} if member_pair else {'b-sooner'}
    workspaces = {a: 'shared-team' if member_pair and a in targets else a for a in accounts}
    tokens = {a: 'synthetic-' + a for a in accounts}
    if warmup_e2e or args.reset_credits:
        tokens = {a: 'e30.' + base64.urlsafe_b64encode(json.dumps({'https://api.openai.com/auth': {
            'chatgpt_account_id': workspace, 'chatgpt_user_id': a}}).encode()).decode().rstrip('=') + '.fixture'
            for a, workspace in workspaces.items()}
    token_accounts = {token: account for account, token in tokens.items()}
    corrected_member = hashlib.sha256(b'codex-member\0b-sooner\0b-sooner').hexdigest()
    corrected_workspace = hashlib.sha256(b'codex\0b-sooner').hexdigest()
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
                return self.send(200, {'available_count': count, 'credits': [{'id': 'fixture-credit',
                    'status': 'available', 'reset_type': 'codex_rate_limits', 'expires_at': '2099-01-01T00:00:00Z'}] if count else []})
            if self.path != '/backend-api/wham/usage':
                errors.append('unexpected quota path ' + self.path)
                return self.send(404, {})
            account = self.account()
            quota_calls.append(account)
            if quota_error:
                return self.send(503, {'error': 'fixture'})
            plan = 'free' if account in free_plans else 'plus'
            if warmup_e2e:
                now = int(time.time())
                if fixture_reset is None:
                    # Keep the first post-reset poll beyond the plugin's 30-second grace.
                    fixture_reset = now - 1 if already_idle else now + 5
                reset = activated.get(account, fixture_reset if now < fixture_reset else now + 18000)
                used = 60 if now < fixture_reset else 1 if account in activated else 0
                return self.send(200, {'plan_type': 'team' if account in targets else plan,
                    'credits': {'has_credits': False, 'unlimited': False},
                    'rate_limit': {'allowed': True, 'limit_reached': False,
                    'primary_window': {'used_percent': used, 'limit_window_seconds': 18000, 'reset_at': reset},
                    'secondary_window': {'used_percent': 5 if account in targets or account in free_plans else 100,
                                         'limit_window_seconds': 604800, 'reset_after_seconds': 86400}}})
            return self.send(200, {'plan_type': plan,
                **({'rate_limit_reset_credits': {'available_count': reset_bank.get(account, 0)}} if args.reset_credits else {}),
                'rate_limit': {
                'allowed': True,
                'primary_window': {'used_percent': 100 if account in exhausted else 0 if account in activated else 20,
                                   'limit_window_seconds': 18000,
                                   'reset_at': int(time.time()) + accounts[account][1] * 60},
                'secondary_window': {'used_percent': 100 if account in weekly else 10,
                                     'limit_window_seconds': 604800,
                                     'reset_after_seconds': 28800 if account == 'd-backup' else 172800}}})

        def do_POST(self):
            nonlocal quota_error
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
                activated[account] = True
                exhausted.discard(account)
                return self.send(200, {'code': 'reset', 'windows_reset': 2})
            if self.path != '/backend-api/codex/responses':
                errors.append('unexpected request path ' + self.path)
                return self.send(404, {})
            account = self.account()
            request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            messages.append(account)
            upstream_requests.append(request)
            text = json.dumps(request.get('input'))
            if warmup_e2e and '"ping"' in text:
                assert 'max_output_tokens' not in request and request['store'] is False
                assert request['instructions'] == 'Reply only with OK.'
                assert self.headers.get('ChatGPT-Account-ID') == workspaces[account]
                if safe_failure:
                    probe_started.set()
                    probe_release.wait(8)
                    return self.send(429, {'error': {'type': 'usage_limit_reached', 'message': 'warmup-only failure', 'resets_at': int(time.time()) + 60}})
            if warmup_e2e:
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
                return self.send(failure_status, {'error': {'type': 'usage_limit_reached' if failure_status == 429 else 'server_error', 'message': 'fixture failure', 'resets_at': int(time.time()) + 60}})
            response = {'id': 'resp_fixture', 'object': 'response', 'status': 'completed', 'model': MODEL,
                        'output': [{'id': 'msg_fixture', 'type': 'message', 'role': 'assistant', 'status': 'completed',
                                    'content': [{'type': 'output_text', 'text': account, 'annotations': []}]}],
                        'usage': {'input_tokens': 1, 'output_tokens': 1, 'total_tokens': 2}}
            events = [
                {'type': 'response.created', 'response': dict(response, status='in_progress', output=[])},
                {'type': 'response.output_text.delta', 'output_index': 0, 'content_index': 0, 'delta': account},
                {'type': 'response.completed', 'response': response}]
            body = ''.join('data: ' + json.dumps(event) + '\n\n' for event in events).encode()
            return self.send(200, body, 'text/event-stream')

    with tempfile.TemporaryDirectory(prefix='qfr-integration-') as directory:
        root = Path(directory)
        cert, key = root / 'cert.pem', root / 'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-keyout', str(key), '-out', str(cert), '-subj', '/CN=chatgpt.com',
                        '-addext', 'subjectAltName=DNS:chatgpt.com'], check=True, capture_output=True)
        server = http.server.ThreadingHTTPServer(('127.0.0.1', 443), Fixture)
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(cert, key)
        server.socket = tls.wrap_socket(server.socket, server_side=True)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        auths = root / 'auths'
        plugins = root / 'plugins'
        auths.mkdir()
        plugins.mkdir()
        warmup_state = root / 'warmup-state'
        if warmup_e2e:
            warmup_state.mkdir(mode=0o700)
            old_claim = {'81c651f716984e4097d10de619248be434969b74344295e830ad9c93e1ba9d2a': int(time.time()) - 7 * 3600} if upgrade else {}
            saved = {}
            if correction:
                now = int(time.time())
                old_claim = {corrected_workspace: now - 24 * 3600, corrected_member: now - 120}
                saved['warmup-cycles.json'] = json.dumps({corrected_member: {'active_end': now + 10800, 'active_read': now - 60}})
            for filename, value in {'warmup-attempts.lock': '', 'warmup-attempts.json': json.dumps(old_claim), 'cpa-management.key': 'synthetic-management-key', **saved}.items():
                f = warmup_state / filename
                f.touch(mode=0o600)
                f.write_text(value)
        for account, (priority, _) in accounts.items():
            (auths / (account + '.json')).write_text(json.dumps({
                'type': 'codex', 'access_token': tokens[account], 'account_id': workspaces[account],
                'email': account + '@example.invalid', 'expired': '2099-01-01T00:00:00Z',
                'disabled': False, 'priority': priority}))
        (plugins / (PLUGIN + '.so')).write_bytes(Path(args.library).read_bytes())
        subprocess.run(['gcc', '-shared', '-fPIC', '/project/tests/competing_scheduler.c', '-o', str(plugins / 'test-scheduler.so')], check=True)
        if args.warmup_probe:
            subprocess.run(['gcc', '-shared', '-fPIC', '-pthread', '-Wall', '-Wextra', '-Werror',
                            '/project/tests/warmup_host_probe.c', '/project/bridge.c', '-o', str(plugins / 'test-warmup-probe.so')], check=True)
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
{f'      warmup_after_reset: true{chr(10)}      warmup_cpa_url: http://127.0.0.1:18318{chr(10)}      warmup_state_dir: {warmup_state}' if warmup_e2e else ''}
    test-scheduler:
      enabled: false
      priority: 200
'''+('''    test-warmup-probe:
      enabled: false
      priority: -100
''' if args.warmup_probe else ''))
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

        def api(path, body=None, method=None, management=True):
            token = 'synthetic-management-key' if management else 'synthetic-client-key'
            request = urllib.request.Request('http://127.0.0.1:18318' + path,
                data=None if body is None else json.dumps(body).encode(),
                headers={'Authorization': 'Bearer ' + token, 'Content-Type': 'application/json'},
                method=method or ('GET' if body is None else 'POST'))
            with opener.open(request, timeout=15) as response:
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

        def ready():
            s = status()
            return len(s['accounts']) == 4 and all(a.get('quota') for a in s['accounts'].values())

        generation = 0

        def configure(**settings):
            nonlocal generation
            generation += 1
            interval = '2m' if generation % 2 else '1m'
            api(BASE + '/config', {'poll_interval': interval, **settings}, 'PATCH')
            wait(lambda: ready() and status()['poll_interval'] == interval + '0s', 'quota refresh')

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
            if args.reset_credits:
                row = lambda: next(a for a in json.loads(api(BASE + '/monitor'))['accounts'] if a['id'] == 'b-sooner.json')
                a = row()
                assert a['can_check_resets'] and a['quota']['reset_credits_available'] == 1, a
                observed_ms = int(datetime.datetime.fromisoformat(a['quota']['read_at']).timestamp() * 1000)
                check_path = f"{BASE}/reset-credits?auth_index={a['auth_index']}&observed_at={observed_ms}"
                try:
                    api(check_path, management=False)
                    raise AssertionError('Client key could access reset credits')
                except urllib.error.HTTPError as exc:
                    assert exc.code in (401, 403), exc.code
                checked = json.loads(api(check_path))
                assert checked['code'] == 'ready' and checked['available_count'] == 1 and reset_calls == [] and messages == [], checked
                before = len(quota_calls)
                result = json.loads(api(BASE + '/reset-credits', {'ticket': checked['ticket']}))
                assert result['code'] == 'reset', result
                wait(lambda: row()['quota']['reset_credits_available'] == 0, 'updated reset count')
                assert quota_calls[before:] == ['b-sooner'], quota_calls[before:]
                try:
                    api(BASE + '/reset-credits', {'ticket': checked['ticket']})
                    raise AssertionError('Duplicate reset ticket was accepted')
                except urllib.error.HTTPError as exc:
                    assert exc.code == 409 and json.loads(exc.read())['code'] == 'check_again'
                assert reset_calls == ['b-sooner'] and not errors, (reset_calls, errors)
                assert message() in accounts
                print('PASS reset credits: authenticated exact-account read and redeem, one POST, targeted quota refresh, and normal routing', flush=True)
                return
            if warmup_e2e:
                def view():
                    return json.loads(api(BASE + '/monitor'))
                def outcome():
                    return {r['id']: r.get('warmup_status') for r in view()['accounts']}
                assert not view().get('warmup_error'), view().get('warmup_error')
                assert all((r['quota']['five_hour']['utilization'] == 0) == already_idle for r in view()['accounts']), 'fixture must start in the requested window state'
                assert not any(r.get('five_hour_idle') for r in view()['accounts']), 'one observation did not prove idle'
                calls = len(quota_calls)
                for _ in range(8): view()
                assert len(quota_calls) == calls and messages == [], 'monitor triggered upstream work'
                if upgrade:
                    def both_held():
                        results = outcome()
                        return all(results.get(a + '.json') == 'upgrade_wait' for a in targets)
                    wait(both_held, 'both members held after upgrade', timeout=255)
                    holds = json.loads((warmup_state/'warmup-upgrade.json').read_bytes())
                    assert set(holds) == set(old_claim), holds
                    record = next(iter(holds.values()))
                    assert record['claim'] == next(iter(old_claim.values()))
                    assert 5 * 3600 + 1190 <= record['hold_until'] - int(time.time()) <= 5 * 3600 + 1202, record
                    assert messages == [], 'upgrade did not block a repeat warmup'
                    assert message() in targets, 'normal routing failed during upgrade hold'
                    assert len(messages) == 1, messages
                    assert json.loads((warmup_state/'warmup-attempts.json').read_bytes()) == old_claim
                    assert not view().get('warmup_error')
                    print('PASS warmup upgrade: saved v0.2.2 workspace claim held both members, created no new claims, and allowed normal routing', flush=True)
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
                    try:
                        assert probe_started.wait(2), 'probe not in flight'
                        assert message() == 'b-sooner'
                    finally:
                        probe_release.set()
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
                state = json.loads((warmup_state/'warmup-attempts.json').read_bytes())
                expected_keys = {hashlib.sha256(f'codex-member\0{workspaces[a]}\0{a}'.encode()).hexdigest() for a in targets}
                if correction:
                    assert state.pop(corrected_workspace) == old_claim[corrected_workspace], state
                    assert not (warmup_state/'warmup-upgrade.json').exists(), 'legacy hold blocked newer member evidence'
                assert set(state) == expected_keys, state
                assert all((fixture_reset < claim <= int(time.time())) if already_idle else claim == fixture_reset
                           for claim in state.values()), state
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
            assert all(field['name'] != 'mode' for field in registered['config_fields']), 'legacy mode still advertised'
            before_monitor = len(quota_calls), len(upstream_requests), status()['picks']
            for _ in range(10):
                monitor = json.loads(api(BASE + '/monitor'))
                assert monitor['version'] and len(monitor['accounts']) == 4
            assert before_monitor == (len(quota_calls), len(upstream_requests), status()['picks']), 'monitor GET triggered polling, inference or selection'
            for method,path in [('POST',resource),('POST',BASE+'/monitor')]:
                try:api(path,{},method);raise AssertionError('Invalid method accepted')
                except urllib.error.HTTPError as exc:assert exc.code in (404,405)
            epoch=monitor['history']['epoch']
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
            assert len(status()['last_decision']['candidates']) == 4, 'all tiers not offered'
            configure()
            assert json.loads(api(BASE+'/monitor'))['history']['epoch']!=epoch,'History epoch did not reset'
            assert status()['selection_policy'] == 'tier_then_five_hour_reset'
            assert status()['weekly_reset_priority_hours'] == 12
            configure(weekly_reset_priority=True)
            assert message() == 'd-backup', 'near weekly reset did not outrank a higher tier'
            assert status()['last_decision']['reason'] == 'near_weekly_reset'
            assert status()['last_decision']['weekly_reset']
            assert json.loads(api(BASE + '/monitor'))['selection_policy'] == 'near_weekly_reset_then_tier_then_five_hour_reset'
            configure(weekly_reset_priority_hours=6)
            assert status()['weekly_reset_priority_hours'] == 6
            assert message() == 'b-sooner', 'eight-hour reset should not qualify at six hours'
            configure(weekly_reset_priority_hours=24)
            assert json.loads(api(BASE + '/monitor'))['weekly_reset_priority_hours'] == 24
            assert message() == 'd-backup', 'eight-hour reset should qualify at 24 hours'
            exhausted.add('d-backup')
            configure()
            assert message() == 'b-sooner', 'five-hour exhaustion did not fall back to the normal order'
            exhausted.remove('d-backup')
            configure(weekly_reset_priority=False)
            assert message() == 'b-sooner', 'turning weekly reset priority off did not restore normal routing'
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
                    assert all(any(account in r for account in ['a-later', 'b-sooner', 'c-third']) for r in replies), 'soak selected outside usable top tier'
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
            assert message() == 'c-third', 'within-tier exhaustion'
            weekly.add('c-third')
            exhausted.add('a-later')
            configure()
            assert message() == 'd-backup', 'top tier did not fall through'
            exhausted.add('d-backup')
            configure()
            count = len(messages)
            try:
                message()
                raise AssertionError('all exhausted succeeded')
            except urllib.error.HTTPError as exc:
                assert exc.code in (429, 503), exc.read()
            assert len(messages) == count, 'known-empty account reached upstream'
            exhausted.clear()
            weekly.clear()
            configure()
            assert message() == 'b-sooner', 'higher tier recovery'
            accounts['b-sooner'][1] = 240
            configure()
            assert message() == 'c-third', 'reset rollover'
            quota_error = True
            api(BASE + '/config', {'poll_interval': '3m'}, 'PATCH')
            wait(lambda: all(s.get('last_error') == 'quota_http_503' for s in status()['accounts'].values()), 'quota error')
            assert message() == 'a-later', 'unknown quota did not delegate to highest tier'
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
            print('PASS CPA integration: authenticated status, enabled routing, all-tier candidates, streaming, '
                  '24 concurrent requests, no request-path polling, five-hour/weekly exhaustion, '
                  'lower-tier failover, all-empty no upstream, recovery, rollover, unknown quota fallback, '
                  '500/502/503/429/401 failover, tool payloads, client cancellation, pinning, model eligibility, disable/reenable filtering, competing scheduler precedence, '
                  'disable rollback, priorities preserved, no token logging.')
            print('CPA SHA256:', hashlib.sha256(Path(args.cpa).read_bytes()).hexdigest())
        except BaseException:
            log.flush()
            log.seek(0)
            print(log.read(), file=sys.stderr)
            raise
        finally:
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
