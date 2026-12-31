"""Run in the server container, with one worker per desktop."""
import json
import os
from pathlib import Path
from queue import Queue
import random
import socket
from statistics import median
import subprocess as sp
import sys
import threading
from time import monotonic as clock, sleep
from urllib.parse import unquote, urlsplit

HOST = '127.0.0.1'
SERVER = (HOST, 8377)
RELAY = (HOST, 8378)
LAN = '500 125000000'
WAN = '25000 6250000'
TEXT = 'UTF8_STRING'
FILES = 'x-special/gnome-copied-files'
SMALL, LARGE, FOLDER, BINARY = '100B', '100KB', 'folder', '10MB'


def contents(kind, serial):
    if kind == BINARY:
        return {'data.bin': random.Random(serial).randbytes(10_000_000)}
    if kind == FOLDER:
        files = {}
        for i in range(20):
            code = ''.join(f'def item_{j}(value):\n    return value * {j + i} + {serial}\n\n'
                           for j in range(250))
            files[f'module{i}.py'] = (code[:9999].rsplit('\n\n', 1)[0] + '\n').ljust(10000).encode()
        return files
    size = 100 if kind == SMALL else 100_000
    line = f'Clipboard sample {serial}. This is a short line of text.\n'.encode()
    return (line * (size // len(line) + 1))[:size]


def offer(target, value, when, owned):
    from Xlib import X, Xatom, display, protocol

    d = display.Display()
    w = d.screen().root.create_window(0, 0, 1, 1, 0, X.CopyFromParent)
    selection = d.intern_atom('CLIPBOARD')
    targets = d.intern_atom('TARGETS')
    atom = d.intern_atom(target)
    sleep(max(0, when - clock()))
    w.set_selection_owner(selection, X.CurrentTime)
    assert d.get_selection_owner(selection) == w
    owned.put(clock())
    while (e := d.next_event()).type != X.SelectionClear:
        if e.type != X.SelectionRequest:
            continue
        prop = e.property or e.target
        if e.target == targets:
            e.requestor.change_property(prop, Xatom.ATOM, 32, [targets, atom])
        elif e.target == atom:
            e.requestor.change_property(prop, atom, 8, value)
        else:
            prop = X.NONE
        e.requestor.send_event(protocol.event.SelectionNotify(
            time=e.time, requestor=e.requestor, selection=selection, target=e.target, property=prop))
        d.flush()
    d.close()


def metrics(pid, reset=False):
    proc = Path('/proc') / str(pid)
    data = {}
    if reset:
        result = sp.run(['tee', proc / 'clear_refs'], input=b'5\n', capture_output=True)
        data['reset'] = result.returncode == 0
    cpu = switches = 0
    for task in (proc / 'task').iterdir():
        cpu += int((task / 'schedstat').read_text().split()[0])
        switches += field(task / 'status', 'voluntary_ctxt_switches')
    mem = {k: int(v.split()[0]) for k, v in
           (line.split(':') for line in (proc / 'smaps_rollup').read_text().splitlines()[1:])}
    data.update(cpu_ns=cpu, wakeups=switches, pss_kib=mem['Pss'],
                private_kib=mem['Private_Clean'] + mem['Private_Dirty'] + mem['Private_Hugetlb'],
                peak_kib=field(proc / 'status', 'VmHWM'))
    return data


def field(path, key):
    return next(int(line.split()[1]) for line in path.read_text().splitlines()
                if line.startswith(key + ':'))


class Desktop:
    def __init__(self, name, code):
        import dbus.service
        from dbus.mainloop.glib import DBusGMainLoop
        from gi.repository import GLib
        from Xlib import X, display
        from Xlib.ext import xfixes

        Path.home().mkdir()
        xvfb = sp.Popen(['Xvfb', os.environ['DISPLAY'], '-displayfd', '1', '-nolisten', 'tcp',
                         '-noreset'], stdout=sp.PIPE)
        assert xvfb.stdout.readline(), 'Xvfb did not start'
        self.events = Queue()
        interface = 'org.freedesktop.Notifications'

        class Notifications(dbus.service.Object):
            @dbus.service.method(interface, in_signature='susssasa{sv}i', out_signature='u')
            def Notify(service, app, replaces, icon, title, body, actions, hints, timeout):
                if title == 'Copied to shared clipboard':
                    self.events.put(clock())
                return replaces or 1

        if name == 'a':
            DBusGMainLoop(set_as_default=True)
            bus = dbus.service.BusName(interface, bus=dbus.SessionBus())
            self.service = Notifications(bus, '/org/freedesktop/Notifications')
            threading.Thread(target=GLib.MainLoop().run, daemon=True).start()
        else:
            d = display.Display()
            w = d.screen().root.create_window(0, 0, 1, 1, 0, X.CopyFromParent)
            d.xfixes_query_version()
            d.xfixes_select_selection_input(w, d.intern_atom('CLIPBOARD'),
                                            xfixes.XFixesSetSelectionOwnerNotifyMask)
            d.sync()

            def watch():
                while True:
                    if d.next_event().owner:
                        self.events.put(clock())

            threading.Thread(target=watch, daemon=True).start()

        result = sp.run(['sclip', 'pair', f'{HOST}:{RELAY[1]}', code, name], capture_output=True)
        assert result.returncode == 0, 'pairing failed'
        self.agent = sp.Popen(['sclip', 'agent'], stdout=sp.DEVNULL, stderr=sp.DEVNULL)
        deadline = clock() + 30
        while b'Connected: true' not in sp.run(['sclip', 'status'], capture_output=True).stdout:
            assert clock() < deadline, 'agent did not connect'
            sleep(.05)

    def stats(self, reset):
        return metrics(self.agent.pid, reset)

    def copy(self, kind, serial, when):
        data = contents(kind, serial)
        if isinstance(data, dict):
            root = Path.home()
            if kind == FOLDER:
                root /= 'source'
                root.mkdir(exist_ok=True)
            for name, value in data.items():
                (root / name).write_bytes(value)
            path = root if kind == FOLDER else root / 'data.bin'
            target, value = FILES, ('copy\n' + path.as_uri()).encode()
        else:
            target, value = TEXT, data
        owned = Queue()
        threading.Thread(target=offer, args=(target, value, when, owned), daemon=True).start()
        return owned.get(timeout=max(0, when - clock()) + 5)

    def popup(self):
        return self.events.get(timeout=30)

    def ready(self, kind, serial):
        received = self.events.get(timeout=30)
        expected = contents(kind, serial)
        target = FILES if isinstance(expected, dict) else TEXT
        pasted = sp.check_output(['xclip', '-selection', 'clipboard', '-o', '-target', target],
                                 timeout=6)
        if target == FILES:
            action, uri = pasted.decode().splitlines()
            assert action == 'copy'
            path = Path(unquote(urlsplit(uri).path))
            if kind == FOLDER:
                assert path.name == 'source'
                pasted = {p.name: p.read_bytes() for p in path.iterdir()}
            else:
                pasted = {path.name: path.read_bytes()}
        assert pasted == expected, 'paste mismatch'
        return received


def worker(name):
    with socket.socket(socket.AF_UNIX) as listener:
        listener.bind('\0bench-' + name)
        listener.listen()
        conn, _ = listener.accept()
    with conn, conn.makefile('r') as requests:
        desktop = Desktop(name, requests.readline().strip())
        conn.sendall(b'true\n')
        for request in requests:
            method, args = json.loads(request)
            result = getattr(desktop, method)(*args)
            conn.sendall((json.dumps(result) + '\n').encode())


class Remote:
    def __init__(self, name):
        self.conn = socket.socket(socket.AF_UNIX)
        deadline = clock() + 10
        while self.conn.connect_ex('\0bench-' + name):
            assert clock() < deadline, 'desktop unavailable'
            sleep(.05)
        self.replies = self.conn.makefile('r')
        self.conn.sendall(sp.check_output(['sclipd', 'pair', '-data', '/tmp/data']).splitlines()[0] + b'\n')
        assert self.replies.readline() == 'true\n'

    def __getattr__(self, method):
        def call(*args):
            self.conn.sendall((json.dumps([method, args]) + '\n').encode())
            return json.loads(self.replies.readline())
        return call


def ping():
    with socket.create_server(SERVER) as listener, socket.create_connection(RELAY) as client:
        peer, _ = listener.accept()
        with peer:
            start = clock()
            for _ in range(100):
                client.sendall(b'x')
                peer.sendall(peer.recv(1))
                assert client.recv(1) == b'x'
            mean_ms = (clock() - start) * 1000 / 100
    assert mean_ms < 1, 'relay ping-pong too slow'
    return round(mean_ms, 3)


def run():
    relay = sp.Popen([sys.argv[1]], stdin=sp.PIPE, stdout=sp.PIPE, text=True)

    def counters(profile=''):
        print(profile, file=relay.stdin, flush=True)
        return json.loads(relay.stdout.readline())

    counters('0 0')
    results = {'ping_ms': ping()}
    print('Relay mean ping-pong (ms)', results['ping_ms'])
    counters(LAN)
    server = sp.Popen(['sclipd', 'serve', '-addr', f'{HOST}:{SERVER[1]}', '-data', '/tmp/data'],
                      stdout=sp.DEVNULL, stderr=sp.DEVNULL)
    deadline = clock() + 10
    while not any(row.split()[1].endswith(f':{SERVER[1]:04X}') and row.split()[3] == '0A'
                  for row in Path('/proc/net/tcp').read_text().splitlines()[1:]):
        assert clock() < deadline, 'server not listening'
        sleep(.05)
    a, b = Remote('a'), Remote('b')

    def snapshot(reset=False):
        daemon = metrics(server.pid, reset)
        for key in ('write_bytes', 'syscw'):
            daemon[key] = field(Path(f'/proc/{server.pid}/io'), key)
        return {'sclipd': daemon, 'sender': a.stats(reset), 'receiver': b.stats(reset)}, counters()

    serial = 0

    def copy(kind, when=0):
        nonlocal serial
        serial += 1
        start = a.copy(kind, serial, when)
        popup = a.popup()
        ready = b.ready(kind, serial)
        return start, popup, ready

    print('Idle LAN (120 s after 30 s settling)')
    print('Process        CPU ms   wakeups   PSS KiB   private KiB')
    sleep(30)
    before, net = snapshot()
    start = clock()
    sleep(120)
    after, end = snapshot()
    elapsed = clock() - start
    idle = results['idle'] = {'seconds': round(elapsed, 3)}
    for name in ('sclipd', 'sender'):
        x, y = before[name], after[name]
        row = idle[name] = dict(cpu_ms=round((y['cpu_ns'] - x['cpu_ns']) / 1e6, 3),
                                wakeups=y['wakeups'] - x['wakeups'],
                                pss_kib=y['pss_kib'], private_kib=y['private_kib'])
        print(f'{name:10} {row["cpu_ms"]:10.3f} {row["wakeups"]:9} {y["pss_kib"]:9} {y["private_kib"]:13}')
    traffic = idle['per_device_hour'] = {
        k: round((end[k] - net[k]) * 3600 / (2 * elapsed), 2) for k in net if k != 'connections'}
    print('Per device/hour       up B     down B  up writes down writes')
    print('               ' + ''.join(f'{traffic[k]:11.2f}' for k in
                                       ('up_bytes', 'down_bytes', 'up_writes', 'down_writes')))

    print('LAN per copy   n    CPU ms (server / send / recv)   write B   syscw   conns      up B     down B')
    for kind, count in [(SMALL, 100), (BINARY, 1)]:
        before, net = snapshot(kind == BINARY)
        start, _, _ = copy(kind)
        for i in range(1, count):
            copy(kind, start + i * .3)
        if kind == SMALL:
            sleep(max(0, start + count * .3 - clock()))
        after, end = snapshot()
        row = results[kind] = {'count': count}
        cpu = row['cpu_ms'] = {k: round((after[k]['cpu_ns'] - before[k]['cpu_ns']) / count / 1e6, 3)
                               for k in before}
        for k in ('write_bytes', 'syscw'):
            row[k] = (after['sclipd'][k] - before['sclipd'][k]) / count
        for k in ('connections', 'up_bytes', 'down_bytes'):
            row[k] = (end[k] - net[k]) / count
        print(f'{kind:10} {count:5}' + ''.join(f'{v:10.3f}' for v in cpu.values()) +
              f' {row["write_bytes"]:10.2f} {row["syscw"]:7.2f} {row["connections"]:7.2f}'
              f' {row["up_bytes"]:10.2f} {row["down_bytes"]:10.2f}')
        if kind == BINARY:
            row['peak_kib'] = {k: after[k]['peak_kib'] for k in after}
            row['reset'] = {k: before[k]['reset'] for k in before}
            print('Peak KiB (server / send / recv)', *row['peak_kib'].values(),
                  'reset', *row['reset'].values())

    latency = results['latency_ms'] = []
    print('Path   State  Copy     n    popup med   popup max   ready med   ready max')
    for profile, settings in [('lan', LAN), ('wan', WAN)]:
        counters(settings)
        _, popup, ready = copy(SMALL)
        for state, count, gap, kinds in [('warm', 10, 2, (SMALL, LARGE, FOLDER, BINARY)),
                                         ('idle', 5, 50, (SMALL, FOLDER))]:
            for kind in kinds:
                popups, receipts = [], []
                for _ in range(count):
                    start, popup, ready = copy(kind, max(popup, ready) + gap)
                    popups.append((popup - start) * 1000)
                    receipts.append((ready - start) * 1000)
                values = [round(f(samples), 3) for samples in (popups, receipts) for f in (median, max)]
                latency.append(dict(profile=profile, state=state, copy=kind, n=count,
                                    popup_median=values[0], popup_max=values[1],
                                    ready_median=values[2], ready_max=values[3]))
                print(f'{profile:6} {state:6} {kind:6} {count:3}' + ''.join(f'{v:12.3f}' for v in values))
    print(json.dumps(results, separators=(',', ':')))


if __name__ == '__main__':
    if sys.argv[1] in ('a', 'b'):
        worker(sys.argv[1])
    else:
        run()
