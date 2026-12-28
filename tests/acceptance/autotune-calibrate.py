"""IPv4 measurements for autotune-calibrate.sh. All times use one monotonic clock."""

import ctypes
import json
import os
import re
import select
import socket
import statistics
import struct
import subprocess
import time


RX = ('ip', 'netns', 'exec', 'v3cal')
ADDRESS = ('192.0.2.2', 7312)
SIZES = (512, 1200, 1500)  # IPv4 bytes, not UDP payload bytes
OFFER_BPS = 3_200_000
START_US, END_US = 1_000_000, 3_500_000


def emit(event, **data):
    print(json.dumps(dict(event=event, **data), separators=(',', ':')), flush=True)


def run(*args):
    return subprocess.check_output(args, text=True, timeout=10)


def offloads(state):
    for prefix, dev in (((), 'v3tx'), (RX, 'v3rx')):
        run(*prefix, 'ethtool', '-K', dev, 'gso', state, 'gro', state, 'tso', state)
        text = run(*prefix, 'ethtool', '-k', dev)
        emit('features', dev=dev, requested=state, ethtool=text)
        for name in ('generic-segmentation', 'generic-receive', 'tcp-segmentation'):
            if not re.search(rf'^{name}-offload: {state}\b', text, re.M):
                raise RuntimeError(f'{dev}: {name}-offload is not {state}')


def counters():
    rows = json.loads(run(*RX, 'tc', '-j', '-s', 'qdisc', 'show', 'dev', 'v3ifb'))
    return next(row for row in rows if row['kind'] == 'netem')


def receiver(kind):
    # Only socket creation needs setns(2). No background echo server or clock sync.
    setns = ctypes.CDLL(None, use_errno=True).setns  # os.setns needs Python 3.12
    with open('/proc/self/ns/net', 'rb') as tx, open('/run/netns/v3cal', 'rb') as rx:
        if setns(rx.fileno(), 0):
            raise OSError(ctypes.get_errno(), 'enter v3cal')
        sock = socket.socket(socket.AF_INET, kind)
        if setns(tx.fileno(), 0):
            raise OSError(ctypes.get_errno(), 'leave v3cal')
    sock.bind(ADDRESS)
    sock.settimeout(2)
    return sock


def us():
    return time.monotonic_ns() // 1000


def idle(tx, rx):
    baseline = {}
    for size in (84, *SIZES):
        samples = []
        for _ in range(9):
            start = us()
            tx.send(bytes(size - 28))
            data, peer = rx.recvfrom(1500)
            rx.sendto(data[:4], peer)
            tx.recv(4)
            samples.append(us() - start)
        baseline[size] = statistics.median(samples)
        emit('idle', ip_bytes=size, rtt_us=samples, median_us=baseline[size])
    return baseline


def udp(tx, rx, size, idle_us, **case):
    # Echo only the sequence number over the unshaped return path. Measure RTT
    # on the load itself: separate probes can be starved by a full drop-tail queue.
    before = counters()
    samples = []  # index = sequence, values = [send_us, echo_us or null]
    interval = size * 8 * 1_000_000 // OFFER_BPS
    start = due = us()
    stop = start + END_US
    drain = stop + 600_000  # 55 full-sized slots serialize in < 340 ms
    while us() < drain:
        now = us()
        if due <= now < stop:
            tx.send(struct.pack('!I', len(samples)) + bytes(size - 32))
            samples.append([now - start, None])
            due = max(due + interval, now)
        wake = due if due < stop and now < stop else drain
        ready, _, _ = select.select([rx, tx], [], [], max(0, wake - us()) / 1e6)
        if rx in ready:
            data, peer = rx.recvfrom(1500)
            rx.sendto(data[:4], peer)
        if tx in ready:
            seq, = struct.unpack('!I', tx.recv(4))
            samples[seq][1] = us() - start
    after = counters()
    received = [(s, r) for s, r in samples if r is not None]
    # Count arrivals in a fixed window, not the drained tail. For loss and
    # delay follow packets *sent* in that window through drain.
    count = sum(START_US <= r < END_US for s, r in received)
    steady = sum(s >= START_US for s, r in samples)
    delay = sorted(r - s - idle_us for s, r in received if s >= START_US)
    lost = len(samples) - len(received)
    if not count or not delay or after['qlen'] or after['packets'] <= before['packets']:
        raise RuntimeError(f'invalid UDP run: {case} size={size} before={before} after={after}')
    emit('udp', **case, ip_bytes=size, idle_us=idle_us, sent=len(samples), lost=lost,
         loss_pct=100 * lost / len(samples), tc_drops=after['drops'] - before['drops'],
         steady_loss_pct=100 * (steady - len(delay)) / steady,
         ip_bps=count * size * 8_000_000 // (END_US - START_US),
         payload_bps=count * (size - 28) * 8_000_000 // (END_US - START_US),
         queue_p50_us=statistics.median(delay), queue_p95_us=delay[(95 * len(delay) - 1) // 100],
         before=before, after=after, send_echo_us=samples)


def tcp(listener, **case):
    # Large stream writes actually exercise segmentation/coalescing, unlike
    # ordinary UDP datagrams. Use a cold connection for both feature settings.
    run('ip', 'tcp_metrics', 'flush', 'all')
    before = counters()
    chunks = []
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as tx:
        tx.settimeout(3)
        tx.connect(ADDRESS)
        with listener.accept()[0] as rx:
            # Reset the stream at cutoff; don't drain queued writes into the next run.
            rx.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack('ii', 1, 0))
            tx.setblocking(False)
            block = bytes(65536)
            start = us()
            queue = []
            next_read = start + 2_000_000
            while us() - start < 7_000_000:
                readable, writable, _ = select.select([rx], [tx], [], .1)
                if writable:
                    tx.send(block)
                if readable:
                    n = len(rx.recv(len(block)))
                    chunks.append([us() - start, n])
                if us() >= next_read:
                    q = counters()
                    queue.append([us() - start, q['qlen'], q['backlog']])
                    next_read += 250_000
            after = counters()
    delivered = sum(n for t, n in chunks if 2_000_000 <= t < 7_000_000)
    if not delivered:
        raise RuntimeError(f'no steady TCP delivery: {case}')
    emit('tcp', **case, payload_bps=delivered * 8 // 5, before=before, after=after, queue_us_packets_bytes=queue,
         tc_drops=after['drops'] - before['drops'], time_us_bytes=chunks)


def main():
    if os.path.samefile('/proc/1/ns/net', '/proc/self/ns/net'):
        raise RuntimeError('run via autotune-calibrate.sh in a new namespace')
    emit('config', kernel=os.uname().release, rate_kbit=2000, delay_ms=80, loss_permille=0,
         packet_bytes=1500, udp_offer_ip_bps=OFFER_BPS, udp_window_us=[START_US, END_US],
         tcp_window_us=[2_000_000, 7_000_000])
    with receiver(socket.SOCK_DGRAM) as rx, socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as tx:
        tx.connect(ADDRESS)
        tx.settimeout(2)
        for state in ('off', 'on'):
            offloads(state)
            for mode in ('40', 'quarter', 'one', 'three'):
                extra = '40' if mode == '40' else f'{mode}:{baseline[84]}'
                text = run('bash', 'autotune-link.sh', 'v3cal', 'v3rx', '2000', '80', '0', '7312', '1500', extra)
                limit = re.search(r'\blimit (\d+)', text)
                if not limit:
                    raise RuntimeError(f'missing IFB limit: {text}')
                case = dict(offloads=state, extra=extra, limit=int(limit[1]))
                emit('link', **case, tc=text)
                if state == 'off' and mode == '40':
                    baseline = idle(tx, rx)
                for size in SIZES:
                    udp(tx, rx, size, baseline[size], **case)
                if mode in ('40', 'one'):
                    with receiver(socket.SOCK_STREAM) as listener:
                        listener.listen()
                        tcp(listener, **case)
                run(*RX, 'tc', 'qdisc', 'del', 'dev', 'v3rx', 'ingress')
                run(*RX, 'ip', 'link', 'del', 'v3ifb')
    emit('complete', frozen_rtt_us=baseline[84])


if __name__ == '__main__':
    main()
