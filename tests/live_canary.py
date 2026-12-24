"""Explicitly authorized, bounded enable -> disable live canary.
Never prints secrets or consumes the shared usage queue. Correlates requests with
read-only Oh My CPA usage records by a unique User-Agent.
"""
import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import shutil
import sqlite3
import time
import urllib.error
import urllib.request
import uuid

import yaml

PLUGIN = 'quota-first-router'
BASE = '/v0/management/plugins/' + PLUGIN


def check_smart_pick(proposal, monitor):
    assert monitor['routing_mode'] == monitor['selection_policy'] == 'smart'
    ready = [c for c in proposal['candidates'] if c['reason'] == 'ready']
    chosen = proposal['auth_id']
    assert any(c['auth_id'] == chosen for c in ready), 'Selected account was not eligible'
    reason = proposal['reason']
    if reason != 'smart_reset':
        # A forecast or a manual choice cannot be reconstructed from reset times.
        assert reason in ('manual_priority', 'smart_forecast', 'smart_capacity', 'smart_stable', 'smart_outside'), reason
        return
    rows = {row['id']: row for row in monitor['accounts']}

    def order(candidate):
        auth_id = candidate['auth_id']
        resets = [candidate.get('weekly_reset')]
        if not rows[auth_id].get('five_hour_idle'):
            resets.append(candidate.get('five_hour_reset'))
        deadline = min((dt.datetime.fromisoformat(value.replace('Z', '+00:00')) for value in resets if value), default=None)
        return deadline is None, deadline, auth_id

    assert chosen == min(ready, key=order)['auth_id'], 'Independent smart reset order check failed'


def main():
    p = argparse.ArgumentParser()
    p.add_argument('--execute-authorized-canary', action='store_true', required=True)
    p.add_argument('--cpa-config', required=True)
    p.add_argument('--omc-env', required=True)
    p.add_argument('--omc-db', required=True)
    p.add_argument('--model', default='gpt-6-luna')
    args = p.parse_args()
    project = Path(__file__).resolve().parents[1]
    config_path = Path(args.cpa_config)
    original = yaml.safe_load(config_path.read_text())
    env = {}
    for line in Path(args.omc_env).read_text().splitlines():
        if '=' in line and not line.startswith('#'):
            k, v = line.split('=', 1)
            env[k] = v.strip().strip('\"\'')
    base = env['OMCPA_CPA_BASE_URL']
    management_key = env['OMCPA_CPA_MANAGEMENT_KEY']
    keys = original.get('access', {}).get('api-keys') or original.get('api-keys')
    client_key = keys[0] if isinstance(keys[0], str) else keys[0]['key']
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    run_id = 'qfr-canary-' + uuid.uuid4().hex
    backup = project / '.local' / run_id
    backup.mkdir(parents=True, mode=0o700)
    os.chmod(backup.parent, 0o700)
    shutil.copyfile(config_path, backup / 'config.yaml')
    os.chmod(backup / 'config.yaml', 0o600)
    report = {'run_id': run_id, 'started_at': dt.datetime.now(dt.timezone.utc).isoformat(),
              'backup_sha256': hashlib.sha256(config_path.read_bytes()).hexdigest(), 'model': args.model}

    def api(path, body=None, method=None, client=False, phase=''):
        req = urllib.request.Request(base + path, data=None if body is None else json.dumps(body).encode(),
            headers={'Authorization': 'Bearer ' + (client_key if client else management_key),
                     'Content-Type': 'application/json', 'User-Agent': run_id + '-' + phase},
            method=method or ('GET' if body is None else 'POST'))
        with opener.open(req, timeout=120 if client else 15) as response:
            return json.load(response)

    def wait(check, label, timeout=100):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            try:
                result = check()
                if result:
                    return result
            except (urllib.error.URLError, KeyError, ValueError):
                pass
            time.sleep(1)
        raise AssertionError('Timed out: ' + label)

    def routing_fields():
        return {p.name: {k: d.get(k, False if k == 'disabled' else 0) for k in ['priority', 'disabled']}
                for p in Path(original['oauth']['auth-dir']).expanduser().glob('codex-*.json')
                for d in [json.loads(p.read_text())]}

    before = routing_fields()
    status = lambda: api(BASE + '/status')
    initial_plugins = api('/v0/management/plugins')
    report['existing_plugins'] = [x['id'] for x in initial_plugins['plugins']]
    report['requests'] = []
    touched = False

    def inference(phase):
        result = api('/v1/responses', {'model': args.model,
                    'input': 'Reply with exactly OK.', 'stream': False,
                    'reasoning': {'effort': 'low'}, 'max_output_tokens': 32}, client=True, phase=phase)
        assert result.get('status') == 'completed', 'Incomplete model response'
        # Wait for OMC's existing collector; never pop the shared CPA usage queue.
        def observation():
            db = sqlite3.connect('file:' + args.omc_db + '?mode=ro', uri=True, timeout=5)
            try:
                rows = db.execute('SELECT auth_index,failed,request_id,model FROM usage_events WHERE user_agent=? ORDER BY id DESC LIMIT 1',
                                  (run_id + '-' + phase,)).fetchall()
                return rows[0] if rows else None
            finally:
                db.close()
        row = wait(observation, 'usage attribution ' + phase, 100)
        assert not row[1], 'Usage event reports failed request'
        return {'phase': phase, 'actual_auth_index': row[0], 'request_id': row[2], 'model': row[3], 'completed': True}

    try:
        # Validate an already installed artifact: copying over a mapped native
        # library is unsafe even when the plugin has been disabled.
        installed = next(p for p in initial_plugins['plugins'] if p['id'] == PLUGIN)
        destination = Path(installed['path'])
        assert destination.is_file(), 'Install a verified release before the canary'
        report['artifact_sha256'] = hashlib.sha256(destination.read_bytes()).hexdigest()
        settings = {'enabled': True, 'priority': 100, 'mode': None, 'poll_interval': '1m', 'max_age': '5m', 'request_timeout': '10s'}
        global_proxy = original.get('requests', {}).get('proxy-url')
        if global_proxy:
            settings['proxy_url'] = global_proxy
        touched = True
        api(BASE + '/config', settings, 'PATCH')
        def ready():
            s = status()
            return s if s.get('accounts') and all(a.get('quota') for a in s['accounts'].values()) else None
        s = wait(ready, 'enabled quota discovery', 150)
        assert s['routing_mode'] == s['selection_policy'] == 'smart'
        report['quota_observations'] = s['accounts']
        active = inference('active')
        s = status()
        active['proposal'] = s['last_decision']
        chosen = active['proposal'].get('auth_id')
        assert chosen and active['actual_auth_index'] == s['accounts'][chosen]['auth_index'], 'Actual account differs from plugin proposal'
        assert s['routed'] > 0, 'Active plugin did not route'
        check_smart_pick(active['proposal'], api(BASE + '/monitor'))
        report['requests'].append(active)
    finally:
        if touched:
            api(BASE + '/enabled', {'enabled': False}, 'PATCH')
            def disabled():
                items = api('/v0/management/plugins')['plugins']
                return any(p['id'] == PLUGIN and not p['effective_enabled'] for p in items)
            wait(disabled, 'disabled rollback')
            report['rollback_disabled'] = True
            try:
                report['requests'].append(inference('rollback'))
            except Exception as exc:
                report['rollback_request_error'] = type(exc).__name__
            report['priorities_and_enabled_preserved'] = routing_fields() == before
        report['finished_at'] = dt.datetime.now(dt.timezone.utc).isoformat()
        (backup / 'report.json').write_text(json.dumps(report, indent=2))
        os.chmod(backup / 'report.json', 0o600)
    assert report['priorities_and_enabled_preserved'], 'Routing fields changed'
    assert 'rollback_request_error' not in report, 'Rollback request failed'
    print('PASS enable/disable live canary; report:', backup / 'report.json')
    print('Plugin remains installed but disabled; account priorities unchanged.')


if __name__ == '__main__':
    main()
