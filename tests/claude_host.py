"""Claude routing against a supplied CPA binary and a local fake provider.

Linux only. bubblewrap removes every network interface but loopback, and all
writes go to a private /tmp: no live CPA, real credential or real provider.
The logins use an ordinary proxy_url and SSL_CERT_FILE to reach the fake
api.anthropic.com; the router's URLs are unchanged.

  python3 tests/claude_host.py --cpa /path/cli-proxy-api --library /path/router.so
"""
import argparse
import datetime
import http.server
import json
import os
from pathlib import Path
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request

from native_namespace_fixture import start_proxy, verify_namespace

PLUGIN = 'quota-first-router'
BASE = '/v0/management/plugins/' + PLUGIN
MODEL = 'claude-sonnet-4-5-20250929'
# Weekly reset order is b, c, a. CPA priority numbers point the other way.
ACCOUNTS = {'a-later': (5, 30), 'b-sooner': (1, 10), 'c-third': (3, 20)}


def launch(args):
    project = Path(__file__).resolve().parents[1]
    cmd = ['bwrap', '--die-with-parent', '--unshare-user', '--unshare-net',
           '--ro-bind', '/', '/', '--dev', '/dev', '--proc', '/proc', '--tmpfs', '/tmp',
           '--ro-bind', str(project), '/tmp/project',
           '--ro-bind', str(Path(args.cpa).resolve(strict=True)), '/tmp/cpa',
           '--ro-bind', str(Path(args.library).resolve(strict=True)), '/tmp/router.so',
           '--', sys.executable, '-B', '/tmp/project/tests/claude_host.py', '--cpa', '/tmp/cpa', '--library', '/tmp/router.so']
    env = {k: v for k, v in os.environ.items() if not k.lower().endswith('_proxy')}
    env.update(QFR_NATIVE_CHILD='1', QFR_PARENT_NET_INODE=str(os.stat('/proc/self/ns/net').st_ino))
    subprocess.run(cmd, env=env, check=True)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--cpa', required=True)
    parser.add_argument('--library', required=True)
    args = parser.parse_args()
    if os.environ.get('QFR_NATIVE_CHILD') != '1':
        return launch(args)
    verify_namespace()

    started = int(time.time())
    five_reset = started + 3600
    weekly_reset = {a: started + days * 86400 for a, (days, _) in ACCOUNTS.items()}
    used_up = set()  # accounts whose next replies report a rejected 5h window
    tokens = {'sk-ant-oat01-fixture-' + a: a for a in ACCOUNTS}
    polls, messages, errors = [], [], []

    def stamp(seconds):
        return datetime.datetime.fromtimestamp(seconds, datetime.timezone.utc).isoformat()

    class Fixture(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def send(self, code, payload, headers=()):
            raw = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
            self.send_response(code)
            for name, value in headers:
                self.send_header(name, value)
            if not any(name == 'Content-Type' for name, _ in headers):
                self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def account(self):
            return tokens.get(self.headers.get('Authorization', '').removeprefix('Bearer '))

        def do_GET(self):
            account = self.account()
            if self.path != '/api/oauth/usage' or not account:
                errors.append('unexpected GET ' + self.path)
                return self.send(404, {})
            polls.append((account, self.headers.get('anthropic-beta'), self.headers.get('User-Agent'), self.headers.get('Accept')))
            return self.send(200, {
                'five_hour': {'utilization': 10, 'resets_at': stamp(five_reset)},
                'seven_day': {'utilization': 20, 'resets_at': stamp(weekly_reset[account])},
                'seven_day_opus': None, 'seven_day_sonnet': None})

        def do_POST(self):
            request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            account = self.account()
            if not self.path.startswith('/v1/messages') or not account:
                errors.append('unexpected POST ' + self.path)
                return self.send(404, {})
            if 'count_tokens' in self.path:
                return self.send(200, {'input_tokens': 1})
            messages.append(account)
            limited = account in used_up
            headers = [
                ('Anthropic-Ratelimit-Unified-5h-Utilization', '1.0' if limited else '0.11'),
                ('Anthropic-Ratelimit-Unified-5h-Reset', str(five_reset)),
                ('Anthropic-Ratelimit-Unified-5h-Status', 'rejected' if limited else 'allowed'),
                ('Anthropic-Ratelimit-Unified-7d-Utilization', '0.21'),
                ('Anthropic-Ratelimit-Unified-7d-Reset', str(weekly_reset[account])),
                ('Anthropic-Ratelimit-Unified-7d-Status', 'allowed')]
            message = {'id': 'msg_fixture', 'type': 'message', 'role': 'assistant', 'model': request['model'],
                       'content': [{'type': 'text', 'text': account}], 'stop_reason': 'end_turn', 'stop_sequence': None,
                       'usage': {'input_tokens': 1, 'output_tokens': 1}}
            if not request.get('stream'):
                return self.send(200, message, headers)
            events = [
                ('message_start', {'type': 'message_start', 'message': dict(message, content=[], stop_reason=None)}),
                ('content_block_start', {'type': 'content_block_start', 'index': 0, 'content_block': {'type': 'text', 'text': ''}}),
                ('content_block_delta', {'type': 'content_block_delta', 'index': 0, 'delta': {'type': 'text_delta', 'text': account}}),
                ('content_block_stop', {'type': 'content_block_stop', 'index': 0}),
                ('message_delta', {'type': 'message_delta', 'delta': {'stop_reason': 'end_turn', 'stop_sequence': None}, 'usage': {'output_tokens': 1}}),
                ('message_stop', {'type': 'message_stop'})]
            raw = ''.join(f'event: {name}\ndata: {json.dumps(data)}\n\n' for name, data in events).encode()
            return self.send(200, raw, headers + [('Content-Type', 'text/event-stream')])

    with tempfile.TemporaryDirectory(prefix='qfr-claude-') as directory:
        root = Path(directory)
        cert, key = root / 'cert.pem', root / 'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-keyout', str(key), '-out', str(cert), '-subj', '/CN=api.anthropic.com',
                        '-addext', 'subjectAltName=DNS:api.anthropic.com'], check=True, capture_output=True)
        server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Fixture)
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(cert, key)
        server.socket = tls.wrap_socket(server.socket, server_side=True)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        proxy = start_proxy(server.server_address, 'api.anthropic.com:443')
        proxy_url = f'http://127.0.0.1:{proxy.server_port}'
        auths, plugins, state = root / 'auths', root / 'plugins', root / 'state'
        auths.mkdir()
        plugins.mkdir()
        state.mkdir(mode=0o700)
        management_key = state / 'cpa-management.key'
        management_key.touch(mode=0o600)
        management_key.write_text('synthetic-management-key')
        for token, account in tokens.items():
            (auths / (account + '.json')).write_text(json.dumps({
                'type': 'claude', 'access_token': token, 'email': account + '@example.invalid',
                'account_uuid': '00000000-0000-4000-8000-' + account.encode().hex()[:12].ljust(12, '0'),
                'organization_uuid': 'org-' + account, 'organization_type': 'claude_max',
                'expired': '2099-01-01T00:00:00Z', 'disabled': False, 'priority': ACCOUNTS[account][1], 'proxy_url': proxy_url}))
        (plugins / (PLUGIN + '.so')).write_bytes(Path(args.library).read_bytes())
        config = root / 'config.yaml'
        config.write_text(f'''config-version: 8
server:
  host: 127.0.0.1
  port: 18318
management:
  allow-remote: false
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
      proxy_url: {proxy_url}
      warmup_cpa_url: http://127.0.0.1:18318
      warmup_state_dir: {state}
      warmup_after_reset: false
''')
        env = {k: v for k, v in os.environ.items() if not k.lower().endswith('_proxy')}
        env.update(SSL_CERT_FILE=str(cert), GOMEMLIMIT='256MiB')
        log = (root / 'host.log').open('w+')
        proc = subprocess.Popen([args.cpa, '--config', str(config), '--local-model'], cwd=root,
                                env=env, stdout=log, stderr=subprocess.STDOUT)
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

        def api(path, body=None, management=True, headers=None):
            token = 'synthetic-management-key' if management else 'synthetic-client-key'
            request = urllib.request.Request('http://127.0.0.1:18318' + path,
                data=None if body is None else json.dumps(body).encode(),
                headers={'Authorization': 'Bearer ' + token, 'Content-Type': 'application/json', **(headers or {})})
            with opener.open(request, timeout=15) as response:
                return json.loads(response.read())

        def monitor():
            return api(BASE + '/monitor')

        def rows():
            return {r['id']: r for r in monitor()['accounts']}

        def wait(check, label, timeout=75):
            deadline = time.monotonic() + timeout
            last = None
            while time.monotonic() < deadline:
                try:
                    last = check()
                    if last:
                        return last
                except (urllib.error.URLError, ValueError, KeyError) as exc:
                    last = repr(exc)
                assert proc.poll() is None, 'CPA exited: ' + label
                time.sleep(.2)
            raise AssertionError(label + ': ' + repr(last))

        def ask():
            body = api('/v1/messages', {'model': MODEL, 'max_tokens': 16,
                                        'messages': [{'role': 'user', 'content': 'Synthetic Claude check'}]},
                       management=False, headers={'anthropic-version': '2023-06-01'})
            return body['content'][0]['text']

        def route(account, reason):
            before = len(messages)
            answer = ask()
            decision = monitor()['history']['decisions'][0]
            got = (answer, decision['provider'], decision['decision'].get('auth_id'), decision['decision']['reason'])
            expected = account + '.json' if reason != 'claude_all_exhausted' else None
            assert messages[before:] == [answer] and got[1:] == ('claude', expected, reason), (got, messages)
            assert account is None or answer == account, (got, messages)
            return answer

        def availability(account, want):
            wait(lambda: rows()[account + '.json']['availability'] == want, f'{account} {want}', timeout=10)

        try:
            wait(lambda: len(rows()) == 3 and all(r['availability'] == 'ready' for r in rows().values()), 'three Claude readings')
            wait(lambda: MODEL in {m['id'] for m in api('/v1/models', management=False)['data']}, 'Claude model registered')
            assert {p[0] for p in polls} == set(ACCOUNTS), polls
            assert {p[1:] for p in polls} == {('oauth-2025-04-20', 'claude-cli/2.1.280 (external, cli)', 'application/json')}, polls
            view = monitor()
            assert all(r['provider'] == 'claude' and r['quota']['plan_type'] == 'max' and r['priority_key'] for r in view['accounts']), view['accounts']
            assert view['total_accounts'] == view['fresh_accounts'] == 3 and view['state'] == 'healthy', view['state']
            print('PASS usage poll: three logins read through the real URL with the expected headers', flush=True)

            route('b-sooner', 'claude_weekly_reset')
            print('PASS earliest weekly reset wins over CPA priority numbers', flush=True)

            manual = view['manual_priority']['claude']
            card = rows()['a-later.json']
            api(BASE + '/manual-priority', {'provider': 'claude', 'action': 'set', 'revision': manual['revision'],
                                            'auth_index': card['auth_index'], 'priority_key': card['priority_key']})
            route('a-later', 'manual_priority')
            api(BASE + '/manual-priority', {'provider': 'claude', 'action': 'clear',
                                            'revision': monitor()['manual_priority']['claude']['revision']})
            route('b-sooner', 'claude_weekly_reset')
            print('PASS Claude manual priority set and cleared', flush=True)

            used_up.add('b-sooner')
            route('b-sooner', 'claude_weekly_reset')  # this reply reports it used up
            availability('b-sooner', 'exhausted')
            used_up.add('c-third')
            route('c-third', 'claude_weekly_reset')
            availability('c-third', 'exhausted')
            print('PASS response headers: a used-up login is skipped for the next weekly reset', flush=True)
            used_up.add('a-later')
            route('a-later', 'claude_only')
            availability('a-later', 'exhausted')
            answered = route(None, 'claude_all_exhausted')
            print(f'PASS all used up: no exclusion or rejection, CPA chose {answered} itself', flush=True)

            history = api(BASE + '/history')
            assert history['persistent'] and not history['storage_error'], history['summary']
            assert {e['provider'] for e in history['events']} == {'claude'}, history['events']
            assert history['summary']['completed'] == 7 and history['summary']['no_picks'] == 1, history['summary']
            assert {e.get('model') for e in history['events'] if e['kind'] != 'reset'} == {MODEL}, history['events']
            log.flush()
            output = (root / 'host.log').read_text()
            assert output.count('claude pick') == 7 and 'claude usage' in output, output[-4000:]
            for private in ('sk-ant-oat01', '@example.invalid claude'):
                assert not any(private in line for line in output.splitlines() if 'quota-first-router: claude' in line)
            assert not errors, errors
            print('PASS history and logs carry provider claude; no unexpected provider requests', flush=True)
        except BaseException:
            log.flush()
            print((root / 'host.log').read_text()[-6000:], file=sys.stderr)
            print('messages', messages, 'errors', errors, 'polls', len(polls), file=sys.stderr)
            raise
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill()


if __name__ == '__main__':
    main()
