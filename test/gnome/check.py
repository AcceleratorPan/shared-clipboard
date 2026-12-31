import os
import subprocess as sp
from hashlib import sha256
from multiprocessing import Pipe, Process
from pathlib import Path
from time import monotonic, sleep
from urllib.parse import unquote, urlsplit

import dbus.service
from dbus.mainloop.glib import DBusGMainLoop
from gi.repository import GLib

TEXT = 'text/plain;charset=utf-8'
URI = 'text/uri-list'
FILES = 'x-special/gnome-copied-files'
HINT = 'x-kde-passwordManagerHint'
NOTIFY = 'org.freedesktop.Notifications'
COPIED = 'Copied to shared clipboard'
DATA = Path('/tmp/server')
ADDRESS = '127.0.0.1:8377'
GNOME = Path('/tmp/gnome')
OTHER = Path('/tmp/other')
popups = []


class Notifications(dbus.service.Object):
    @dbus.service.method(NOTIFY, in_signature='susssasa{sv}i', out_signature='u')
    def Notify(self, app, replaces, icon, title, body, actions, hints, timeout):
        popups.append((str(title), str(body)))
        return replaces or 1


def wait(condition, seconds=8):
    context = GLib.MainContext.default()
    deadline = monotonic() + seconds
    while monotonic() < deadline:
        while context.iteration(False):
            pass
        if condition():
            return True
        sleep(.01)
    return False


def wayland(pipe):
    os.environ.update(GDK_BACKEND='wayland', GSK_RENDERER='cairo')
    import gi
    gi.require_version('Gtk', '4.0')
    gi.require_version('Gdk', '4.0')
    from gi.repository import Gdk, Gio, Gtk
    import hint

    Gtk.init()
    window = Gtk.Window()
    clipboard = window.get_clipboard()
    name = 'org.gnome.Mutter.RemoteDesktop'
    bus = Gio.bus_get_sync(Gio.BusType.SESSION, None)
    path, = bus.call_sync(name, '/org/gnome/Mutter/RemoteDesktop', name,
                          'CreateSession', None, None, 0, -1, None).unpack()
    session = Gio.DBusProxy.new_sync(bus, 0, None, name, path, name + '.Session', None)
    session.Start()
    session.NotifyKeyboardKeycode('(ub)', 88, True)
    session.NotifyKeyboardKeycode('(ub)', 88, False)
    window.present()
    assert wait(window.is_active), 'No Wayland keyboard focus'

    def paste(mime):
        result = []

        def finished(output, task):
            output.splice_finish(task)
            result.append(output.steal_as_bytes().get_data())

        def opened(clip, task):
            stream, _ = clip.read_finish(task)
            output = Gio.MemoryOutputStream.new_resizable()
            output.splice_async(stream, Gio.OutputStreamSpliceFlags.CLOSE_TARGET,
                                0, None, finished)

        clipboard.read_async([mime], 0, None, opened)
        if wait(lambda: result):
            return result[0]

    class SecretOffer(dict):
        requested = False

        def __getitem__(self, mime):
            if mime == HINT:
                self.requested = True
            return super().__getitem__(mime)

    while True:
        while not pipe.poll():
            GLib.MainContext.default().iteration(False)
            sleep(.002)
        request = pipe.recv()
        if request is None:
            window.close()
            session.Stop()
            return
        assert window.is_active(), 'Wayland window lost focus'
        if isinstance(request, tuple):
            offered = wait(lambda: not clipboard.is_local() and all(
                clipboard.get_formats().contain_mime_type(m) for m in request))
            pipe.send([paste(m) for m in request] if offered else [None] * len(request))
        elif HINT in request:
            data = SecretOffer(request)
            dispatcher = hint.offer(window.get_display(), data, session, wait)
            pipe.send(wait(lambda: data.requested))
        else:
            providers = [Gdk.ContentProvider.new_for_bytes(k, GLib.Bytes.new(v))
                         for k, v in request.items()]
            clipboard.set_content(Gdk.ContentProvider.new_union(providers))
            window.get_display().sync()
            pipe.send(True)


def agent(home, env, command):
    home.mkdir()
    code = sp.check_output(['sclipd', 'pair', '-data', DATA], text=True).splitlines()[0]
    sp.check_call(['sclip', 'pair', ADDRESS, code, home.name], env=env)
    sp.Popen([*command, 'sclip', 'agent'], env=env, stderr=sp.DEVNULL)
    assert wait(lambda: b'Connected: true' in sp.run(
        ['sclip', 'status'], env=env, capture_output=True).stdout), f'{home.name} not connected'


def commits():
    return log.read_text().count('commit channel=')


def xcopy(data, target='UTF8_STRING'):
    sp.run(['xclip', '-selection', 'clipboard', '-i', '-target', target], env=other,
           input=data, stdout=sp.DEVNULL, stderr=sp.DEVNULL, check=True)


def xpaste(target='UTF8_STRING', env=None):
    return sp.run(['xclip', '-selection', 'clipboard', '-o', '-target', target],
                  env=env, stdout=sp.PIPE, stderr=sp.DEVNULL, timeout=8).stdout


def gtk(request):
    pipe.send(request)
    return pipe.recv()


def paths(data):
    return [Path(unquote(urlsplit(uri).path)) for uri in data.decode().splitlines()
            if uri.startswith('file://')]


def received(home, path, content):
    return (path.is_relative_to(home / '.cache/sclip/incoming') and
            path.is_file() and path.read_bytes() == content)


def report(n, ok, detail):
    global failed
    failed |= not ok
    print(f'{n}. {"PASS" if ok else "FAIL"} {detail}', flush=True)


pipe, client = Pipe()
window = Process(target=wayland, args=(client,), daemon=True)
window.start()
client.close()
DBusGMainLoop(set_as_default=True)
service = Notifications(dbus.service.BusName(NOTIFY, bus=dbus.SessionBus()),
                        '/org/freedesktop/Notifications')
log = Path('/tmp/server.log')
with log.open('wb') as output:
    sp.Popen(['sclipd', 'serve', '-v', '-addr', ADDRESS, '-data', DATA], stderr=output)
other = dict(os.environ, HOME=str(OTHER), DISPLAY=':11')
xvfb = sp.Popen(['Xvfb', other['DISPLAY'], '-displayfd', '1', '-nolisten', 'tcp',
                 '-noreset'], stdout=sp.PIPE)
assert xvfb.stdout.readline(), 'Xvfb failed to start'
assert wait(lambda: 'start' in log.read_text()), 'server did not start'
agent(GNOME, dict(os.environ, HOME=str(GNOME)), [])
agent(OTHER, other, ['dbus-run-session', '--'])

failed = False
counts = [commits()]
text = 'Hello, мир!\nこんにちは مرحبا 🦊'
gtk({TEXT: text.encode()})
delivered = wait(lambda: xpaste(env=other) == text.encode() and popups)
wait(lambda: len(popups) > 1, 2)
report(1, delivered and popups == [(COPIED, f'Text, {len(text)} characters')],
       f'Wayland → other, exact text and popup ({len(text)} characters, {len(popups)} popup)')
counts.append(commits())

reply = 'Retour de 東京'.encode()
xcopy(reply)
report(2, gtk((TEXT,))[0] == reply, 'other → Wayland, exact text')
counts.append(commits())

single = GNOME / 'one.bin'
folder = GNOME / 'two files'
folder.mkdir()
single.write_bytes(b'\x00\xffone')
(folder / 'inside').write_bytes(b'inner\0bytes')
uris = [single.as_uri(), folder.as_uri()]
gtk({URI: ('\r\n'.join(uris) + '\r\n').encode(), FILES: ('copy\n' + '\n'.join(uris)).encode()})
wait(lambda: len(paths(xpaste(URI, other))) == 2)
items = {p.name: p for p in paths(xpaste(URI, other))}
report(3, items.keys() == {single.name, folder.name} and
       received(OTHER, items[single.name], single.read_bytes()) and
       received(OTHER, items[folder.name] / 'inside', (folder / 'inside').read_bytes()),
       'Wayland → other, file and folder contents')
counts.append(commits())

back = OTHER / 'return folder'
back.mkdir()
(back / 'nested').write_bytes(b'back\0again')
xcopy((back.as_uri() + '\r\n').encode(), URI)
uris, files = gtk((URI, FILES))
report(4, bool(uris and files and files.startswith(b'copy\n')) and
       len(paths(uris)) == 1 and paths(uris) == paths(files) and
       paths(uris)[0].name == back.name and
       received(GNOME, paths(uris)[0] / 'nested', (back / 'nested').read_bytes()),
       'other → Wayland, both file formats and folder contents')
counts.append(commits())

requested = gtk({TEXT: b'private sample', HINT: b'secret'})
wait(lambda: commits() != counts[-1], 2)
counts.append(commits())
report(5, requested and counts[-1] == counts[-2], f'secret suppressed, hint requested={requested}')
report(6, counts == [0, 1, 2, 3, 4, 4], f'server commits {counts}')

large = b'abc' * 1_000_000
gtk({TEXT: large})
wait(lambda: len(xpaste(env=other)) == len(large))
forward = sha256(xpaste(env=other)).digest() == sha256(large).digest()
reverse = b'xyz' * 1_000_000
xcopy(reverse)
back_ok = gtk((TEXT,))[0] == reverse
report(7, forward and back_ok, f'3 MB, forward SHA-256 match={forward}, reverse exact={back_ok}')

start, notices = commits(), len(popups)
last = b'last copy before exit'
gtk({TEXT: last})
shared = wait(lambda: xpaste(env=other) == last and len(popups) > notices)
pipe.send(None)
window.join()
retained = xpaste() == last
wait(lambda: False, 3)
delta, shown = commits() - start, len(popups) - notices
report(8, shared and window.exitcode == 0 and retained and delta == shown == 1,
       f'3 s after exit, retained={retained}, commits={delta}, popups={shown}')
raise SystemExit(int(failed))
