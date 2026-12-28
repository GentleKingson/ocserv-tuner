import contextlib
import io
import json
from pathlib import Path
import shlex
import subprocess
import sys
import unittest
from unittest.mock import patch

import endpoint
import mesh


EXAMPLE = Path(__file__).with_name('example.txt')
LINES = EXAMPLE.read_text().splitlines()


class MeshTest(unittest.TestCase):
    def test_default_plan(self):
        out = io.StringIO()
        with patch.object(sys, 'argv', ['mesh', str(EXAMPLE)]), contextlib.redirect_stdout(out), \
                patch.object(mesh, 'measure', side_effect=AssertionError):
            self.assertEqual(mesh.main(), 0)
        jobs = [json.loads(line) for line in out.getvalue().splitlines()]
        self.assertEqual(len(jobs), 24)
        self.assertEqual(sum(j['group'] == 'holdout' for j in jobs), 6)
        for job in jobs:
            self.assertEqual(job['group'] == 'holdout', job['server']['alias'] == 'sg')
        cmd = mesh.ssh('client', jobs[2], 'test')
        self.assertIn('-oStrictHostKeyChecking=yes', cmd)
        self.assertEqual(cmd[-2], 'dmit')
        self.assertIn('ip netns exec gz-dmit', cmd[-1])

    def test_reject_inventory(self):
        for lines in [LINES[:-1], LINES + LINES[-1:], ['holdout unknown'] + LINES[1:]]:
            with self.assertRaises(ValueError):
                list(mesh.plan(lines))
        for field, bad in [('gz', '-proxy'), ('gz-hk', '../ns'), ('vpns0', 'x;id'), ('10.77.1.1', '203.0.113.3')]:
            with self.assertRaises(ValueError):
                list(mesh.plan([s.replace(field, bad) for s in LINES]))

    def test_route(self):
        link = dict(linkinfo=dict(info_kind='tun', info_data=dict(type='tun')),
                    flags=['UP', 'LOWER_UP'], addr_info=[dict(local='10.1.1.1')])
        route = {'dev': 'tun0', 'from': '10.1.1.1'}
        for change in [{}, {'dev': 'eth0'}, {'gateway': '10.1.1.3'}, {'type': 'local'}]:
            replies = [json.dumps([link]), json.dumps([dict(route, **change)])]
            with patch.object(subprocess, 'check_output', side_effect=replies), \
                    self.assertRaises(ValueError) if change else contextlib.nullcontext():
                endpoint.check_route('tun0', '10.1.1.1', '10.1.1.2')
        for bad in [dict(link, flags=['UP']), dict(link, linkinfo=dict(info_kind='tun', info_data=dict(type='tap')))]:
            replies = [json.dumps([bad]), json.dumps([route])]
            with patch.object(subprocess, 'check_output', side_effect=replies), self.assertRaises(ValueError):
                endpoint.check_route('tun0', '10.1.1.1', '10.1.1.2')

    def test_loopback(self):
        # Only the test substitutes the tunnel guard and SSH transport. Keep the
        # real subprocess lifecycle, device binding, TCP, echo and JSON protocol.
        ssh = mesh.ssh

        def local(role, job, token):
            remote = shlex.split(ssh(role, job, token)[-1])
            args = remote[remote.index('-c') + 2:]
            args[1:4] = ['lo', '127.0.0.1', '127.0.0.1']
            code = (f'import sys; sys.path.insert(0, {str(EXAMPLE.resolve().parent)!r}); '
                    'import endpoint; endpoint.check_route = lambda *a: None; '
                    'endpoint.run(*sys.argv[1:7], *map(int, sys.argv[7:]))')
            return [sys.executable, '-B', '-c', code, *args]

        with patch.object(mesh, 'ssh', local), patch.object(mesh, 'LIMIT', 524289):
            for job in list(mesh.plan(LINES))[:2]:
                result = mesh.measure(job)
                self.assertEqual(result['received_bytes'], mesh.LIMIT)
                for phase in ('idle', 'load', 'after'):
                    self.assertTrue(any(result['rtt_ms'][phase]))

    def test_abort(self):
        server = 'import sys; print("ready", flush=True); assert not sys.stdin.read()'
        commands = [[sys.executable, '-c', server], [sys.executable, '-c', 'exit(1)']]
        with patch.object(mesh, 'ssh', side_effect=commands), self.assertRaises(subprocess.CalledProcessError):
            mesh.measure({})


if __name__ == '__main__':
    unittest.main()
