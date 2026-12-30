"""Linux-only native runner: bubblewrap isolates the network, not credentials alone."""
import http.server
import os
from pathlib import Path
import select
import socket
import subprocess
import sys
import threading


def verify_namespace():
    if sys.platform != 'linux':
        raise RuntimeError('Native isolation requires Linux')
    # Compare against the launcher's original network namespace.
    try:
        parent_inode = int(os.environ['QFR_PARENT_NET_INODE'])
    except (KeyError, ValueError) as exc:
        raise RuntimeError('Missing launcher network namespace identity') from exc
    if os.stat('/proc/self/ns/net').st_ino == parent_inode:
        raise RuntimeError('Refusing native fixture in the launcher network namespace')
    interfaces = {name for _, name in socket.if_nameindex()}
    if interfaces != {'lo'}:
        raise RuntimeError(f'Refusing network namespace with external interfaces: {interfaces}')
    routes = Path('/proc/net/route').read_text().splitlines()[1:]
    if routes:
        raise RuntimeError(f'Refusing network namespace with IPv4 routes: {routes}')
    routes6 = Path('/proc/net/ipv6_route').read_text().splitlines()
    if any(line.split()[-1] != 'lo' for line in routes6):
        raise RuntimeError('Refusing network namespace with external IPv6 routes')


def launch(args):
    if sys.platform != 'linux':
        raise RuntimeError('--native-isolated requires Linux and bubblewrap')
    project = Path(__file__).resolve().parents[1]
    mounts = ['--ro-bind', str(project), '/tmp/project',
              '--ro-bind', str(Path(args.cpa).resolve(strict=True)), '/tmp/cpa',
              '--ro-bind', str(Path(args.library).resolve(strict=True)), '/tmp/router.so']
    forwarded = ['--cpa', '/tmp/cpa', '--library', '/tmp/router.so', '--native-isolated']
    if args.combo_library:
        mounts += ['--ro-bind', str(Path(args.combo_library).resolve(strict=True)), '/tmp/combo.so']
        forwarded += ['--combo-library', '/tmp/combo.so']
    if args.warmup_probe:
        forwarded += ['--warmup-probe', args.warmup_probe, '--probe-lifecycle', args.probe_lifecycle]
    for enabled, flag in ((args.reset_credits, '--reset-credits'), (args.early_recovery, '--early-recovery'),
                          (args.manual_priority, '--manual-priority'), (args.routing_strategy, '--routing-strategy')):
        if enabled:
            forwarded.append(flag)
    env = {k: v for k, v in os.environ.items() if not k.lower().endswith('_proxy')}
    env.update(QFR_NATIVE_CHILD='1', QFR_UI_FIXTURE='0')
    # Root is read-only; all writes, including fixture config and credentials, use
    # the namespace's own /tmp. No host ports, host files, or Docker are changed.
    cmd = ['bwrap', '--die-with-parent', '--unshare-user', '--unshare-net',
           '--ro-bind', '/', '/', '--dev', '/dev', '--proc', '/proc',
           '--tmpfs', '/tmp', *mounts,
           '--', sys.executable, '/tmp/project/tests/host_integration.py', *forwarded]
    env['QFR_PARENT_NET_INODE'] = str(os.stat('/proc/self/ns/net').st_ino)
    subprocess.run(cmd, env=env, check=True)


def start_proxy(target, authority='chatgpt.com:443'):
    class Proxy(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_CONNECT(self):
            if self.path != authority:
                self.send_error(403)
                return
            with socket.create_connection(target, timeout=10) as upstream:
                self.send_response(200)
                self.end_headers()
                while True:
                    # Longer than any stream a scenario holds open.
                    readable, _, _ = select.select([self.connection, upstream], [], [], 120)
                    if not readable:
                        return
                    for source in readable:
                        try:
                            data = source.recv(65536)
                            if not data:
                                return
                            (upstream if source is self.connection else self.connection).sendall(data)
                        except OSError:
                            return

    server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Proxy)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server
