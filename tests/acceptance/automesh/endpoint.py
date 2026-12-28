"""One disposable endpoint, run with python3 -I -c inside the selected netns."""
import json
import os
import socket
import subprocess
import sys
import threading
import time


def check_route(dev, local, peer):
    def ip(*args):
        item, = json.loads(subprocess.check_output(['ip', '-j', *args]))
        return item

    link = ip('-d', '-4', 'addr', 'show', 'dev', dev)
    route = ip('-4', 'route', 'get', peer, 'from', local)
    if (link['linkinfo']['info_kind'] != 'tun' or link['linkinfo']['info_data']['type'] != 'tun'
            or 'UP' not in link['flags'] or 'LOWER_UP' not in link['flags']
            or local not in [a['local'] for a in link['addr_info']]
            or route['dev'] != dev or route.get('type', 'unicast') != 'unicast'
            or 'gateway' in route or route['from'] != local):
        raise ValueError('expected direct route over the selected VPN tunnel')


def echo(udp, peer, token):
    for _ in range(256):
        data, addr = udp.recvfrom(64)
        if addr[0] == peer and data.startswith(token):
            udp.sendto(data, addr)


def probe(udp, token, phase, samples, stop):
    for seq in range(200):
        packet = token + bytes([seq])
        label = phase[0]
        start = time.monotonic()
        udp.send(packet)
        delay = None
        while True:
            left = start + 0.5 - time.monotonic()
            if left <= 0:
                break
            udp.settimeout(left)
            try:
                if udp.recv(64) == packet:
                    delay = round((time.monotonic() - start) * 1000, 3)
                    break
            except socket.timeout:
                break
        samples[label].append(delay)
        if stop.wait(max(0, start + 0.1 - time.monotonic())):
            break


def transfer(conn, send, limit, seconds, rate):
    start = time.monotonic()
    total = 0
    if send:
        block = bytes(16384)
        # Avoid queuing several seconds of unsent payload on a slow tunnel.
        conn.setsockopt(socket.IPPROTO_TCP, socket.TCP_NOTSENT_LOWAT, len(block))
        next_send = start
        while total < limit:
            wait = next_send - time.monotonic()
            if wait > 0:
                time.sleep(wait)
            if time.monotonic() - start >= seconds:
                break
            chunk = block[:limit - total]
            next_send = time.monotonic() + len(chunk) / rate
            conn.sendall(chunk)
            total += len(chunk)
        conn.shutdown(socket.SHUT_WR)
    else:
        while True:
            chunk = conn.recv(65536)
            if not chunk:
                break
            total += len(chunk)
            if total > limit:
                raise ValueError('payload limit exceeded')
    return {'bytes': total, 'seconds': time.monotonic() - start}


def watch_controller(done):
    if os.read(0, 5) != b'done\n':
        os._exit(1)  # SSH EOF, including cancellation while blocked in accept
    done.set()


def run(role, dev, local, peer, direction, token, limit, seconds, rate):
    check_route(dev, local, peer)
    server = role == 'server'
    token = token.encode()
    tcp = socket.socket()
    udp = socket.socket(type=socket.SOCK_DGRAM)
    if server:
        tcp.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    for sock in (tcp, udp):
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, dev.encode() + b'\0')
        sock.bind((local, 45201 if server else 0))
    tcp.settimeout(seconds + 15)
    done = threading.Event()
    if server:
        threading.Thread(target=watch_controller, args=(done,), daemon=True).start()
        tcp.listen(1)
        threading.Thread(target=echo, args=(udp, peer, token), daemon=True).start()
        print('ready', flush=True)
        conn, addr = tcp.accept()
        conn.settimeout(seconds + 5)
        with conn.makefile('rb') as header:
            if addr[0] != peer or header.read(len(token)) != token:
                raise ValueError('unexpected client')
        conn.sendall(b'+')
    else:
        udp.connect((peer, 45201))
        samples = {'idle': [], 'load': [], 'after': []}
        phase = ['idle']
        worker = threading.Thread(target=probe, args=(udp, token, phase, samples, done), daemon=True)
        worker.start()
        time.sleep(1)
        conn = tcp
        conn.connect((peer, 45201))
        conn.sendall(token)
        if conn.recv(1) != b'+':
            raise ValueError('unexpected server')
        phase[0] = 'load'

    result = transfer(conn, server == (direction == 'download'), limit, seconds, rate)
    if direction == 'upload':
        if server:
            conn.sendall(b'+')
        elif conn.recv(1) != b'+':
            raise ValueError('missing receipt')
    if server:
        done.wait()  # keep echo alive through the client's recovery window
    else:
        phase[0] = 'after'
        time.sleep(1)
        done.set()
        worker.join()
        result['rtt_ms'] = samples
    print(json.dumps(result), flush=True)


if __name__ == '__main__':
    # A failed echo worker invalidates this one-shot measurement.
    def abort(args):
        sys.excepthook(args.exc_type, args.exc_value, args.exc_traceback)
        os._exit(1)

    threading.excepthook = abort
    run(*sys.argv[1:7], *map(int, sys.argv[7:]))
