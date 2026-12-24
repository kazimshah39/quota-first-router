"""Three-plugin delivery-history integration, used only by host_integration.py."""
import hashlib
import http.server
import json
import re
import threading
import time
import urllib.error

BASE = '/v0/management/plugins/quota-first-router'
COMBO = '/v0/management/plugins/cpa-combo-access'
MODEL = 'gpt-6-luna'


def start_fallback():
    class Fallback(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            self.server.calls.append(request)
            chunk = {'id': 'fixture-fallback', 'object': 'chat.completion.chunk', 'created': 1,
                     'model': 'fixture-fallback', 'choices': [{'index': 0, 'delta': {'content': 'fallback answer'}, 'finish_reason': None}]}
            end = {**chunk, 'choices': [{'index': 0, 'delta': {}, 'finish_reason': 'stop'}]}
            usage = {**chunk, 'choices': [], 'usage': {'prompt_tokens': 3, 'completion_tokens': 1, 'total_tokens': 4}}
            payload = b''.join(b'data: ' + json.dumps(row).encode() + b'\n\n' for row in (chunk, end, usage)) + b'data: [DONE]\n\n'
            self.send_response(200)
            self.send_header('Content-Type', 'text/event-stream')
            self.send_header('Content-Length', str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

    server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Fallback)
    server.calls = []
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server


def run_combo_history(api, wait, messages, upstream_requests, errors, fallback):
    def read(path):
        return json.loads(api(path))

    def history():
        return read(BASE + '/history')

    for path in (BASE + '/history',):
        try:
            api(path, management=False)
            raise AssertionError('client key accessed routing history')
        except urllib.error.HTTPError as exc:
            assert exc.code in (401, 403), exc.code

    settings = read(COMBO + '/settings')
    combo_id = '1' * 32
    scope = hashlib.sha256(b'cli-proxy-api:caller-scope:v1\0synthetic-client-key').hexdigest()
    settings.update(combos=[{'id': combo_id, 'name': 'fixture-combo', 'enabled': True,
                             'models': [{'model': MODEL, 'provider': 'codex'}, 'fixture-fallback']}],
                    keys={scope: {'combos': [combo_id], 'direct_models': []}})
    api(COMBO + '/settings', settings, 'PUT')
    initial = history()
    assert initial['summary']['completed'] == 0, initial
    previous = max((row['sequence'] for row in initial['events']), default=0)
    references = set()
    for empty in (False, True):
        prompt = 'QFR_COMBO_EMPTY' if empty else 'QFR_COMBO_NORMAL'
        before_messages, before_fallback = len(messages), len(fallback.calls)
        before = history()['summary'].copy()
        raw = api('/v1/responses', {'model': 'fixture-combo', 'input': prompt, 'stream': True}, management=False)
        assert (b'fallback answer' if empty else b'b-sooner') in raw, raw[:1000]
        assert len(messages) == before_messages + 1 and len(fallback.calls) == before_fallback + int(empty), (messages, fallback.calls)
        assert prompt in json.dumps(upstream_requests[-1]['input'])
        def completed():
            page = history()
            rows = [row for row in page['events'] if row['sequence'] > previous]
            if sum(row['kind'] == 'delivery' for row in rows) >= 1 and sum(row['kind'] == 'execution' for row in rows) >= 1:
                return page, rows
            return None

        page, rows = wait(completed, 'joined delivery and upstream execution')
        picks = [row for row in rows if row['kind'] == 'pick']
        executions = [row for row in rows if row['kind'] == 'execution']
        deliveries = [row for row in rows if row['kind'] == 'delivery']
        assert len(picks) == len(executions) == len(deliveries) == 1, rows
        assert len(picks[0]['candidates']) == 4 and not picks[0].get('candidates_truncated', False), picks[0]
        ref = picks[0].get('selection_ref', '')
        assert re.fullmatch(r'[0-9a-f]{16}', ref) and ref not in references, rows
        references.add(ref)
        assert all(row.get('selection_ref') == ref for row in executions + deliveries), rows
        assert deliveries[0].get('outcome') == ('empty_stream' if empty else 'forwarded'), deliveries
        assert (executions[0].get('input_tokens'), executions[0].get('output_tokens')) == (1, 1), executions
        summary = page['summary']
        assert summary['completed'] - before['completed'] == 1, (before, summary)
        assert summary['input_tokens'] - before['input_tokens'] == 1, (before, summary)
        assert summary['output_tokens'] - before['output_tokens'] == 1, (before, summary)
        rendered = json.dumps(rows)
        for private in ('synthetic-client-key', 'synthetic-b-sooner', 'b-sooner.json', prompt):
            assert private not in rendered, rendered
        # Delayed duplicate deliveries or usage must not appear after a completed request.
        time.sleep(0.5)
        later = history()
        assert [r for r in later['events'] if r['sequence'] > previous] == rows, later
        assert later['summary'] == summary, later['summary']
        previous = max(row['sequence'] for row in rows)
    assert not errors, errors
    print('PASS matched CPA + Combo + router: offered roster, authenticated history, pseudonymous joins, '
          'forwarded and empty-stream delivery, fallback, upstream usage once, and no replay', flush=True)
