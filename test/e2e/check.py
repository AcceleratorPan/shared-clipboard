"""Host drives three private workers over docker exec's stdin and stdout."""
import hashlib
import json
import os
from pathlib import Path
import subprocess as sp
import sys
import threading
import time
from urllib.parse import unquote, urlsplit
if len(sys.argv) > 1:
    from item import read_item
    from relay import Relay

ADDRESS = '127.0.0.1:8377'
DATA = Path('/tmp/data')
CACHE = Path.home() / '.cache/sclip'
GNOME = 'x-special/gnome-copied-files'
COPIED = 'Copied to shared clipboard'
READY = 'Files ready on shared clipboard'
FOLDER = 'Album 東京'
SINGLE = 'unique-β.bin'
TREE = {'пусто': None, 'صور': None, 'صور/山.txt': '剪貼板', 'run-me.sh': '#!/bin/sh\nexit 0\n'}
LINK = 'skipped-link'
MB = 1_000_000


def wait(condition, seconds=8, interval=.04):
    deadline = time.monotonic() + seconds
    while not condition():
        if time.monotonic() >= deadline:
            return False
        time.sleep(interval)
    return True


def sha(stream):
    digest = hashlib.sha256()
    for block in iter(lambda: stream.read(MB), b''):
        digest.update(block)
    return digest.hexdigest()


class Server:
    def start(self):
        with open('/tmp/server.log', 'ab') as log:
            starts = self.logs().count('INFO start')
            self.process = sp.Popen(['sclipd', 'serve', '-v', '-addr', ADDRESS, '-data', DATA],
                                    stdout=log, stderr=log)
        assert wait(lambda: self.logs().count('INFO start') > starts), 'server did not start'

    def pair(self):
        return sp.check_output(['sclipd', 'pair', '-data', DATA], text=True).splitlines()[0]

    def revoke(self):
        devices = sp.check_output(['sclipd', 'devices', '-data', DATA], text=True)
        device = next(line.split()[0] for line in devices.splitlines() if line.split()[1] == 'beta')
        sp.check_call(['sclipd', 'revoke', '-data', DATA, device])

    def commits(self):
        return self.logs().count('commit channel=')

    def snapshot(self):
        return {str(p): (p.stat().st_size, p.stat().st_mtime_ns) for p in DATA.rglob('*')}

    def text(self):
        items = list(DATA.rglob('text.item'))
        if len(items) == 1:
            return read_item(items[0], SINGLE)

    def files(self):
        item = DATA / 'files.item'
        if not item.exists():
            return None
        return read_item(item, SINGLE)

    def partial(self):
        path = DATA / 'files.item.tmp'
        return path.stat().st_size if path.exists() else 0

    def downloads(self):
        return self.logs().count('method=GET route=/v1/files ')

    def monitor(self):
        self.stop = threading.Event()
        self.peak = [0, 0]
        self.gap = 0
        self.samples = 0
        self.overlap = False
        self.deleted = 0

        def sample():
            previous = time.monotonic()
            while True:
                now = time.monotonic()
                self.gap = max(self.gap, now - previous)
                previous = now
                # Include each unlinked data inode once, even with several readers.
                deleted = {}
                for fd in Path(f'/proc/{self.process.pid}/fd').iterdir():
                    target = os.path.realpath(fd)
                    if target == str(DATA / 'files.item') and (DATA / 'files.item.tmp').exists():
                        self.overlap = True
                    if target.startswith(str(DATA) + '/') and target.endswith(' (deleted)'):
                        st = sp.run(['stat', '-Lc', '%i %s %b', fd], capture_output=True)
                        if not st.returncode:
                            inode, size, blocks = map(int, st.stdout.split())
                            deleted[inode] = size, blocks * 512
                self.deleted = max(self.deleted, sum(v[0] for v in deleted.values()))
                for i, flag in enumerate(('-sb', '-sB1')):
                    du = sp.run(['du', flag, DATA], capture_output=True)
                    if du.returncode == 0:
                        total = int(du.stdout.split()[0]) + sum(v[i] for v in deleted.values())
                        self.peak[i] = max(self.peak[i], total)
                self.samples += 1
                if self.stop.wait(.02):
                    return

        self.sampler = threading.Thread(target=sample)
        self.sampler.start()

    def metrics(self):
        self.stop.set()
        self.sampler.join()
        cgroup = Path('/sys/fs/cgroup')
        events = dict(line.split() for line in (cgroup / 'memory.events').read_text().splitlines())
        status = Path(f'/proc/{self.process.pid}/status').read_text()
        resident = next(int(line.split()[1]) * 1024 for line in status.splitlines() if line.startswith('VmHWM:'))
        return [*self.peak, int((cgroup / 'memory.peak').read_text()), int(events['oom_kill']),
                self.samples, round(self.gap * 1000, 2), resident, self.overlap, self.deleted]

    def kill(self):
        self.process.kill()
        self.process.wait()

    def interrupt(self):
        if not wait(lambda: self.partial() >= 60 * MB, 90, .002):
            return 0
        self.kill()
        return self.partial()

    def recovered(self):
        return [not list(DATA.rglob('*.tmp')), self.files()]

    def logs(self):
        return Path('/tmp/server.log').read_text()


def xclip(*args, **kwargs):
    return sp.run(['xclip', '-selection', 'clipboard', *args], stderr=sp.DEVNULL,
                  timeout=6, **kwargs)


def paste(target='UTF8_STRING'):
    result = xclip('-o', '-target', target, stdout=sp.PIPE)
    if result.returncode == 0:
        return result.stdout.decode()


def offer(values, ready, takeovers):
    from Xlib import X, Xatom, display, protocol

    d = display.Display()
    w = d.screen().root.create_window(0, 0, 1, 1, 0, X.CopyFromParent)
    selection = d.intern_atom('CLIPBOARD')
    targets = d.intern_atom('TARGETS')
    data = {d.intern_atom(k): v.encode() for k, v in values.items()}
    manager = not values
    if manager:
        previous = d.get_selection_owner(selection)
        ready.set()
        if not wait(lambda: d.get_selection_owner(selection) != previous):
            d.close()
            return
    while True:
        if manager:
            text = paste()
            if not text:
                break
            data = {d.intern_atom('UTF8_STRING'): text.encode()}
        w.set_selection_owner(selection, X.CurrentTime)
        if d.get_selection_owner(selection) != w:
            break
        if manager:
            takeovers.append(text)
        else:
            ready.set()
        # After the first takeover X11 tells the manager about each new owner.
        while (e := d.next_event()).type != X.SelectionClear:
            if e.type != X.SelectionRequest:
                continue
            prop = e.property or e.target
            if e.target == targets:
                e.requestor.change_property(prop, Xatom.ATOM, 32, [targets, *data])
            elif e.target in data:
                e.requestor.change_property(prop, e.target, 8, data[e.target])
            else:
                prop = X.NONE
            e.requestor.send_event(protocol.event.SelectionNotify(
                time=e.time, requestor=e.requestor, selection=selection, target=e.target, property=prop))
            d.flush()
        if not manager:
            break
    d.close()


class Desktop:
    def __init__(self):
        import dbus.service
        from dbus.mainloop.glib import DBusGMainLoop
        from gi.repository import GLib

        Path.home().mkdir()
        xvfb = sp.Popen(['Xvfb', os.environ['DISPLAY'], '-displayfd', '1', '-nolisten', 'tcp',
                         '-noreset'], stdout=sp.PIPE)
        assert xvfb.stdout.readline(), 'Xvfb did not start'
        self.popups = []
        self.takeovers = []
        interface = 'org.freedesktop.Notifications'

        class Notifications(dbus.service.Object):
            @dbus.service.method(interface, in_signature='susssasa{sv}i', out_signature='u')
            def Notify(service, app, replaces, icon, title, body, actions, hints, timeout):
                self.popups.append([str(title), str(body)])
                return replaces or 1

        DBusGMainLoop(set_as_default=True)
        name = dbus.service.BusName(interface, bus=dbus.SessionBus())
        self.service = Notifications(name, '/org/freedesktop/Notifications')
        threading.Thread(target=GLib.MainLoop().run, daemon=True).start()

    def pair(self, code, name):
        self.old_logs = ''
        address = ADDRESS
        if name == 'alpha':
            self.relay = Relay()
            address = '127.0.0.1:' + str(self.relay.server_address[1])
        pair = sp.run(['sclip', 'pair', address, code, name], capture_output=True, timeout=30)
        if pair.returncode:
            return [None, 'pairing failed']
        self.start()
        return [json.loads((Path.home() / '.config/sclip/config.json').read_text())['token'], '']

    def start(self):
        with open('/tmp/agent.output', 'ab') as log:
            self.agent = sp.Popen(['sclip', 'agent'], stdout=log, stderr=log)

    def kill(self):
        self.agent.kill()
        self.agent.wait()
        self.old_logs += (CACHE / 'agent.log').read_text()

    def arm(self, mode):
        self.relay.arm(mode)

    def hit(self):
        return self.relay.hit.wait(8)

    def release(self):
        self.relay.release.set()

    def start_get(self):
        self.get = sp.Popen(['sclip', 'get', 'files'], stdout=sp.PIPE, stderr=sp.PIPE)

    def finish_get(self):
        self.release()
        return self.get.wait(timeout=35)

    def command(self, *args):
        cmd = sp.run(['sclip', *args], capture_output=True, text=True, timeout=120)
        return [cmd.returncode, (cmd.stdout + cmd.stderr).strip()]

    def connected(self, state):
        return wait(lambda: f'Connected: {str(state).lower()}' in self.command('status')[1], 40)

    def notices(self):
        return self.popups

    def copy(self, text):
        xclip('-i', input=text.encode(), stdout=sp.DEVNULL, check=True)

    def burst(self, texts):
        start = time.monotonic()
        for i, text in enumerate(texts):
            time.sleep(max(0, start + i * .3 - time.monotonic()))
            self.copy(text)

    def text(self):
        return paste()

    def own(self, values):
        ready = threading.Event()
        threading.Thread(target=offer, args=(values, ready, self.takeovers), daemon=True).start()
        assert ready.wait(5), 'X11 owner did not start'

    def managed(self):
        return self.takeovers

    def file(self, name, mb=0):
        path = Path.home() / name
        digest = None
        if name == FOLDER:
            path.mkdir()
            for part, body in TREE.items():
                p = path / part
                if body is None:
                    p.mkdir()
                else:
                    p.write_text(body)
            (path / 'run-me.sh').chmod(0o755)
            (path / LINK).symlink_to('run-me.sh')
        elif name == SINGLE:
            path.write_bytes(b'one\x00file')
        else:
            with path.open('wb') as f:
                for _ in range(mb):
                    f.write(os.urandom(MB))
            if mb != 195:
                with path.open('rb') as f:
                    digest = sha(f)
        self.own({GNOME: 'copy\n' + path.as_uri(), 'text/uri-list': path.as_uri() + '\r\n'})
        return digest

    def pasted(self, name):
        lines = (paste(GNOME) or '').splitlines()
        if len(lines) != 2 or lines[0] != 'copy':
            return
        path = Path(unquote(urlsplit(lines[1]).path))
        if path.name != name or not path.exists():
            return
        if name == FOLDER:
            tree = {str(p.relative_to(path)): None if p.is_dir() else p.read_bytes().decode()
                    for p in path.rglob('*')}
            return [tree, os.access(path / 'run-me.sh', os.X_OK)]
        if name == SINGLE:
            return path.read_bytes().decode()
        with path.open('rb') as f:
            return sha(f)

    def incoming(self):
        return sorted(str(p) for p in (CACHE / 'incoming').rglob('*'))

    def progress(self, name):
        for p in (CACHE / 'incoming').glob('*/' + name):
            if p.parent.with_suffix('.part').exists():
                return p.stat().st_size
        return 0

    def discard(self, name):
        (Path.home() / name).unlink(missing_ok=True)
        for path in (CACHE / 'incoming').glob('*/' + name):
            path.unlink()

    def logs(self):
        return self.old_logs + Path('/tmp/agent.output').read_text() + (CACHE / 'agent.log').read_text()


class Worker:
    def __init__(self, role):
        session = [] if role == 'server' else ['dbus-run-session', '--']
        self.proc = sp.Popen(['docker', 'exec', '-i', 'sclip-e2e-' + role, *session,
                              'python3', '/test/check.py', role],
                             stdin=sp.PIPE, stdout=sp.PIPE, text=True)

    def __getattr__(self, method):
        def call(*args):
            print(json.dumps([method, args]), file=self.proc.stdin, flush=True)
            return json.loads(self.proc.stdout.readline())
        return call


STEPS = [
    'Multilingual text and popup',
    'Reverse text and replacement',
    'Folder, empty directory, executable and skipped link',
    'Independent channels and explicit gets',
    'Single-file replacement',
    'No loops',
    'Clipboard manager takeovers',
    '30 MB opt-in transfer and SHA-256',
    '120/150/185 MB SHA-256 and 195 MB refusal',
    'SIGKILL, recovery and reconnect',
    'Offline copy, reconnect and explicit recopy',
    'Secret selection ignored',
    'Pause in both directions and resume',
    'Revocation',
    '20 copies at 300 ms intervals',
    'Server and agent log privacy',
    'Live file delivery before commit',
    'Sender SIGKILL during live delivery',
    'Lost reply, exactly one popup and commit',
    'Server SIGKILL preserves both channels and automatic sync',
    'Pause survives agent restart and resume restores sharing',
]

results = {}
errors = []
failed = False


def check(ok, reason):
    if not ok:
        errors.append(reason)


def emit(n, detail=''):
    global failed
    failed |= bool(errors)
    result = 'FAIL' if errors else 'PASS'
    results[n] = f'{n:2} {result} {STEPS[n-1]}' + (f' ({detail})' if detail else '')
    if errors:
        results[n] += ' — ' + ', '.join(errors)
    errors.clear()
    if n <= 14 or n == 16:
        print(results[n])
    if n == 14:
        print(results[15])
    if n == 16:
        for i in range(17, len(STEPS) + 1):
            print(results[i])


def run():
    server = Worker('server')
    a, b = Worker('a'), Worker('b')
    server.start()
    tokens = []
    for desktop, name in [(a, 'alpha'), (b, 'beta')]:
        code = server.pair()
        token, error = desktop.pair(code, name)
        if error:
            errors.append(name + ' ' + error)
        else:
            tokens.extend([code, token])
            check(desktop.connected(True), name + ' did not connect')
    if errors:
        reason = ', '.join(errors)
        for step, label in enumerate(STEPS, 1):
            print(f'{step:2} FAIL {label} — setup blocked ({reason})')
        sys.exit(1)

    previous_logs = [0, 0, 0]

    def report(n, detail=''):
        for i, worker in enumerate((server, a, b)):
            lines = worker.logs().splitlines()
            if errors:
                for line in lines[previous_logs[i]:]:
                    if i == 0 and ('channel=' in line or 'route=' in line or 'ERROR' in line):
                        errors.append(line.split(' device=')[0])
                    elif 'could not receive an item' in line:
                        errors.append(('alpha' if i == 1 else 'beta') + ' could not receive an item')
            previous_logs[i] = len(lines)
        emit(n, detail)

    texts = []
    names = [FOLDER, SINGLE, LINK, *TREE, '山.txt']

    def copy(src, text, dst=None):
        texts.append(text)
        src.copy(text)
        if dst:
            check(wait(lambda: dst.text() == text), 'paste mismatch')

    def command(desktop, *args):
        check(desktop.command(*args)[0] == 0, 'sclip ' + ' '.join(args) + ' failed')

    def popup(desktop, before, title, body):
        expected = [title, body]
        check(wait(lambda: expected in desktop.notices()[before:]), 'missing or incorrect ' + title)

    counts = [server.commits()]

    def settled():
        time.sleep(2)
        counts.append(server.commits())

    first = 'Hello, мир! مرحبًا 👋\nこんにちは世界\n' * 45
    copy(a, first, b)
    expected = [COPIED, f'Text, {len(first):,} characters']
    check(server.text() == first, 'compressed text or CRC-32C')
    check(wait(lambda: expected in a.notices()), 'text popup/count')
    settled()
    check(a.notices() == [expected] and not b.notices(), 'popup count')
    report(1)

    second = 'Return trip — Καλημέρα 🧭'
    copy(b, second, a)
    settled()
    check(server.text() == second, 'stored text mismatch')
    report(2)

    def folder():
        check(wait(lambda: b.pasted(FOLDER) == [TREE, True]), 'folder paste, tree or mode')

    before = len(a.notices())
    a.file(FOLDER)
    folder()
    size = sum(len(body.encode()) for body in TREE.values() if body)
    popup(a, before, COPIED, f'{FOLDER}, {size} bytes. 1 link or special file was skipped.')
    settled()
    report(3)

    check(server.text() == second, 'text lost')
    command(b, 'get', 'text')
    check(b.text() == second, 'get text paste mismatch')
    command(b, 'get', 'files')
    folder()
    settled()
    report(4)

    b.file(SINGLE)
    check(wait(lambda: a.pasted(SINGLE) == 'one\x00file'), 'file paste mismatch')
    settled()
    check(server.files() == [SINGLE, 'one\x00file'], 'stored file contents or CRC-32C')
    report(5)
    check(counts == [0, 1, 2, 3, 3, 4], 'unexpected commits')
    report(6, 'commits ' + ', '.join(map(str, counts)))

    b.own({})
    managed = ['manager echo one', 'manager echo two']
    commits = server.commits()
    for i, text in enumerate(managed):
        copy(a, text)
        check(wait(lambda: b.managed() == managed[:i+1]), 'no selection takeover')
        time.sleep(2)
        check(b.text() == text and server.commits() == commits + i + 1, 'echo or wrong paste')
    report(7, f'{len(b.managed())} takeovers, {server.commits() - commits} commits')

    def large(src, mb):
        name = f'payload-{mb}.bin'
        names.append(name)
        before = len(src.notices())
        digest = src.file(name, mb)
        popup(src, before, 'Not shared', 'The files are over 20 MB. Run sclip send to share them.')
        return name, digest

    def transfer(src, dst, mb):
        before = len(dst.notices())
        if mb == 30:
            snapshot, incoming, gets = server.snapshot(), dst.incoming(), server.downloads()
            commits = server.commits()
        name, digest = large(src, mb)
        if mb == 30:
            time.sleep(2)
            check(server.commits() == commits and server.snapshot() == snapshot, 'automatic server change')
        if mb == 150:
            # Hold a second reader of the 120 MB item through its replacement.
            a.arm('download')
            a.start_get()
            check(a.hit() and wait(lambda: a.progress('payload-120.bin') > 0), 'old download did not start')
        command(src, 'send')
        if mb == 150:
            check(a.finish_get() != 0, 'old download was not aborted')
        popup(dst, before, READY, f'{name}, {mb} MB. Run sclip get files.')
        if mb == 30:
            time.sleep(2)
            check(dst.incoming() == incoming and server.downloads() == gets, 'automatic download')
        command(dst, 'get', 'files')
        check(dst.pasted(name) == digest, f'{mb} MB SHA-256 mismatch')
        src.discard(name)
        dst.discard(name)
        return [name, digest]

    transfer(a, b, 30)
    report(8)

    server.monitor()
    transfer(a, b, 120)
    transfer(b, a, 150)
    previous = transfer(a, b, 185)
    commits = server.commits()
    name, _ = large(b, 195)
    rc, message = b.command('send')
    check(rc != 0 and '189 MB' in message, '195 MB refusal unclear or missing')
    b.discard(name)
    check(server.commits() == commits, '195 MB committed')
    apparent, allocated, memory, kills, samples, gap, resident, overlap, deleted = server.metrics()
    # The transfers are over. The Python CRC loop would starve the sampler.
    check(server.files() == previous, '185 MB item lost or damaged, including CRC-32C')
    check(overlap, 'no open download during replacement')
    check(max(apparent, allocated) <= 200 * MB, 'disk limit exceeded')
    check(not kills, 'OOM kill')
    check(gap <= 100, 'sampling gap over 100 ms')
    report(9,
           f'overlap={overlap}, apparent {apparent}, allocated {allocated}, unlinked peak {deleted}, '
           f'sclipd peak {resident}, container peak {memory}, '
           f'oom_kill {kills}, {samples} samples, max gap {gap} ms')

    name, digest = large(b, 150)
    sender = threading.Thread(target=b.command, args=('send',))
    sender.start()
    partial = server.interrupt()
    check(0 < partial < 150 * MB, 'missed partial upload')
    sender.join()  # Exhaust the real client's retries while the server is down.
    b.discard(name)
    if partial:
        server.start()

    def reconnect():
        for desktop in (a, b):
            check(desktop.connected(True), 'agent did not reconnect')

    reconnect()
    clean, stored = server.recovered()
    check(clean, 'leftover temporary file')
    check(stored in (None, [name, digest]), 'unexpected recovered files item')
    copy(a, 'post-crash reconnect', b)
    report(10,
           f'{partial} bytes in flight, channel {"empty" if stored is None else "occupied"}')

    commits = server.commits()
    server.kill()
    check(a.connected(False), 'alpha stayed connected')
    before = len(a.notices())
    offline = 'offline explicit retry'
    copy(a, offline)
    check(wait(lambda: any(n[0] == 'Not shared' for n in a.notices()[before:])), 'offline popup')
    server.start()
    reconnect()
    time.sleep(2)
    check(server.commits() == commits and server.text() != offline, 'automatic upload')
    copy(a, offline, b)
    report(11)

    commits, notices = server.commits(), a.notices()
    texts.append('private hint sample')
    a.own({'UTF8_STRING': texts[-1], 'x-kde-passwordManagerHint': 'secret'})
    time.sleep(2)
    check(server.commits() == commits and a.notices() == notices, 'secret upload or popup')
    report(12)

    command(b, 'pause')
    old = b.text()
    paused = 'paused incoming sample'
    copy(a, paused)
    check(wait(lambda: server.text() == paused), 'alpha upload')
    time.sleep(2)
    check(b.text() == old, 'received while paused')
    commits = server.commits()
    copy(b, 'paused outgoing sample')
    time.sleep(2)
    check(server.commits() == commits and server.text() == paused, 'uploaded while paused')
    command(b, 'resume')
    copy(a, 'resumed transfer', b)
    report(13)

    live = 'stream-success.bin'
    broken = 'stream-interrupted.bin'
    names.extend([live, broken])

    def begin_stream(name):
        before = server.commits()
        a.arm('upload')
        digest = a.file(name, 18)
        check(a.hit(), 'relay did not hold upload')
        check(wait(lambda: b.progress(name) > 0), 'no partial file at receiver')
        received, uploaded = b.progress(name), server.partial()
        check(0 < received < 18 * MB and 0 < uploaded < 18 * MB and
              server.commits() == before, 'not in flight')
        return digest, received, uploaded

    digest, received, uploaded = begin_stream(live)
    a.release()
    check(wait(lambda: b.pasted(live) == digest), 'completed paste SHA-256 mismatch')
    check(not any(p.endswith('.part') for p in b.incoming()), 'leftover .part')
    check(server.files() == [live, digest], 'stored live file or CRC-32C')
    a.discard(live)
    report(17, f'{received} bytes received with {uploaded} bytes on server')

    baseline = 'clipboard before interrupted upload'
    copy(a, baseline, b)
    initial, commits = b.incoming(), server.commits()
    _, received, uploaded = begin_stream(broken)
    a.kill()
    a.release()
    check(wait(lambda: not server.partial() and b.incoming() == initial), 'partial data remained')
    time.sleep(2)
    check(b.text() == baseline, 'previous clipboard lost')
    check(server.commits() == commits and server.files() == [live, digest], 'previous item lost or changed')
    a.discard(broken)
    b.discard(live)
    report(18, f'{received} bytes received before sender stopped')
    a.start()
    check(a.connected(True), 'alpha restart failed')

    retry = 'copy with lost response'
    before, commits = len(a.notices()), server.commits()
    a.arm('lose reply')
    copy(a, retry, b)
    check(a.hit(), 'reply not intercepted')
    message = f'Text, {len(retry)} characters'
    popup(a, before, COPIED, message)
    time.sleep(2)
    check(a.notices()[before:] == [[COPIED, message]], 'popup count')
    check(server.commits() == commits + 1 and server.text() == retry, 'commit count or payload')
    report(19)

    server.kill()
    server.start()
    reconnect()
    check(server.text() == retry and server.files() == [live, digest], 'stored item or CRC-32C')
    copy(a, 'first post-restart copy', b)
    copy(b, 'second post-restart copy', a)
    report(20)

    command(b, 'pause')
    b.kill()
    b.start()
    check(b.connected(True) and 'Paused: true' in b.command('status')[1], 'pause state lost')
    commits = server.commits()
    copy(b, 'paused after restart')
    time.sleep(2)
    check(server.commits() == commits, 'committed while paused')
    command(b, 'resume')
    copy(b, 'resumed after restart', a)
    check(server.commits() == commits + 1, 'resume commit count')
    report(21)

    # Revocation ends beta's session, so run the burst while both agents are paired.
    burst = [f'rapid sample {i:02}' for i in range(20)]
    texts.extend(burst)
    a.burst(burst)
    check(wait(lambda: b.text() == burst[-1] and server.text() == burst[-1]), 'wrong last text')
    report(15)

    before = len(b.notices())
    start = time.monotonic()
    server.revoke()
    notice = 'This device is no longer paired. Run sclip pair.'
    check(wait(lambda: any(n[1] == notice for n in b.notices()[before:]),
               20 - (time.monotonic() - start)), 'no revocation popup within 20 s')
    elapsed = time.monotonic() - start
    commits = server.commits()
    copy(b, 'revoked device sample')
    time.sleep(2)
    check(server.commits() == commits and server.text() == burst[-1], 'revoked upload')
    report(14, f'{elapsed:.2f} s to popup')

    for source, worker in [('server', server), ('alpha', a), ('beta', b)]:
        logs = worker.logs()
        for kind, values in [('text', texts + first.splitlines()), ('file name', names),
                             ('token', tokens + [t.split('.')[-1] for t in tokens])]:
            check(not any(value in logs for value in values), f'{source} leaked {kind}')
    report(16)
    sys.exit(int(failed))


if __name__ == '__main__':
    if len(sys.argv) == 1:
        run()
    else:
        worker = Server() if sys.argv[1] == 'server' else Desktop()
        for request in sys.stdin:
            method, arguments = json.loads(request)
            print(json.dumps(getattr(worker, method)(*arguments)), flush=True)
