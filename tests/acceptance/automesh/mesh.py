#!/usr/bin/env python3
import argparse
import ipaddress
import itertools
import json
import os
import re
import secrets
import select
import shlex
import subprocess
import sys
import time
from pathlib import Path


LIMIT = 8 * 1024 * 1024
SECONDS = 8
RATE = 2 * 1024 * 1024
PRIVATE = [ipaddress.ip_network(s) for s in ('10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16')]


def endpoint(alias, ns, dev, addr):
    for name in (alias, ns, dev):
        if not re.fullmatch('[a-zA-Z][a-zA-Z0-9_-]{0,62}', name):
            raise ValueError('invalid SSH alias, namespace or interface')
    ip = ipaddress.IPv4Address(addr)
    if len(dev) > 15 or not any(ip in net for net in PRIVATE):
        raise ValueError('expected short device and RFC1918 address')
    return dict(alias=alias, ns=ns, dev=dev, ip=str(ip))


def plan(lines):
    rows = [line.split() for line in lines if line.strip() and not line.startswith('#')]
    (tag, holdout), *pairs = rows
    links = {}
    for row in pairs:
        if len(row) != 8:
            raise ValueError('expected two alias/ns/device/IP tuples per row')
        server, client = endpoint(*row[:4]), endpoint(*row[4:])
        key = server['alias'], client['alias']
        if key in links or server['ip'] == client['ip']:
            raise ValueError('duplicate pair or identical addresses')
        links[key] = server, client
    nodes = sorted({s for s, c in links})
    if (tag != 'holdout' or holdout not in nodes or len(set(map(str.lower, nodes))) != 4
            or len(nodes) != 4
            or set(links) != set(itertools.permutations(nodes, 2))):
        raise ValueError('expected one holdout server and 12 directed pairs among four aliases')
    for (s, c), (server, client) in links.items():
        for direction in ('download', 'upload'):
            yield dict(group='holdout' if s == holdout else 'main', server=server, client=client,
                       direction=direction, max_bytes=LIMIT, send_seconds=SECONDS, rate_Bps=RATE)


def ssh(role, job, token):
    local = job[role]
    peer = job['client' if role == 'server' else 'server']
    script = Path(__file__).with_name('endpoint.py').read_text()
    remote = ['timeout', '-k', '1', '35' if role == 'server' else '20',
              'ip', 'netns', 'exec', local['ns'], 'python3', '-I', '-c', script,
              role, local['dev'], local['ip'], peer['ip'], job['direction'], token,
              str(LIMIT), str(SECONDS), str(RATE)]
    return ['ssh', '-T', '-S', 'none', '-oBatchMode=yes', '-oStrictHostKeyChecking=yes',
            '-oClearAllForwardings=yes', '-oForwardAgent=no', '-oConnectTimeout=6',
            local['alias'], 'set --; if [ "$(id -u)" != 0 ]; then set -- sudo -n; fi; '
                            'exec "$@" ' + shlex.join(remote)]


def measure(job):
    token = secrets.token_hex(16)
    with subprocess.Popen(ssh('server', job, token), stdin=subprocess.PIPE,
                          stdout=subprocess.PIPE, text=True) as server:
        try:
            if not select.select([server.stdout], [], [], 10)[0] or os.read(server.stdout.fileno(), 6) != b'ready\n':
                raise RuntimeError('server not ready')
            client = subprocess.run(ssh('client', job, token), stdin=subprocess.DEVNULL,
                                    stdout=subprocess.PIPE, text=True, timeout=28, check=True)
            output, _ = server.communicate('done\n', timeout=5)
            if server.returncode:
                raise RuntimeError('server failed')
        finally:
            if server.poll() is None:
                server.stdin.close()
                try:
                    server.wait(timeout=2)
                except subprocess.TimeoutExpired:
                    server.kill()
    s, c = json.loads(output), json.loads(client.stdout)
    rx = c if job['direction'] == 'download' else s
    if not 0 < s['bytes'] == c['bytes'] <= LIMIT or rx['seconds'] <= 0:
        raise ValueError('invalid transfer')
    return dict(received_bytes=rx['bytes'], receive_seconds=rx['seconds'],
                goodput_bps=round(8 * rx['bytes'] / rx['seconds']), rtt_ms=c['rtt_ms'])


def main():
    parser = argparse.ArgumentParser(allow_abbrev=False)
    parser.add_argument('inventory', type=Path)
    parser.add_argument('--execute', choices=['main', 'holdout'])
    args = parser.parse_args()
    try:
        jobs = list(plan(args.inventory.read_text().splitlines()))
    except (OSError, ValueError) as exc:
        parser.error(str(exc))
    for job in jobs:
        if not args.execute:
            print(json.dumps(dict(job, status='plan')))
            continue
        if args.execute != job['group']:
            continue
        job['start_unix'] = time.time()
        try:
            job.update(measure(job))
            if not all(job['rtt_ms'].get(p) for p in ('idle', 'load', 'after')):
                raise ValueError('missing RTT phase')
            job['status'] = 'measured'
        except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError, KeyboardInterrupt) as exc:
            job.update(status='failed', error=type(exc).__name__)
            print(json.dumps(job), flush=True)
            return 1
        print(json.dumps(job), flush=True)
    return 0


if __name__ == '__main__':
    sys.exit(main())
