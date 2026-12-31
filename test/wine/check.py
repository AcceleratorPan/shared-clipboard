"""Drive only the isolated desktops. Keep command output (including status) private."""
import struct
import subprocess as sp
import time
import zlib
from pathlib import PurePosixPath, PureWindowsPath
from urllib.parse import unquote

WIN = 'sclip-wine-win'
LIN = 'sclip-wine-linux'
SERVER = 'sclip-wine-server'
CLI = ['wine', '/bin-test/sclip.exe']
HELPER = ['wine', '/bin-test/helper.exe']
LOG = '/wine/drive_c/users/root/AppData/Local/sclip/agent.log'
DATA = '/var/lib/sclipd/'
failed = False


def run(container, *args, data=b''):
    return sp.run(['docker', 'exec', '-i', container, *args], input=data, capture_output=True)


def report(n, ok, detail):
    global failed
    failed |= not ok
    print(f'{n:2} {"PASS" if ok else "FAIL"} {detail}')


def wait(test):
    end = time.monotonic() + 6
    while not test():
        if time.monotonic() > end:
            return False
        time.sleep(.1)
    return True


def cli(*args):
    return run(WIN, *CLI, *args)


def helper(*args):
    return run(WIN, *HELPER, *args).returncode == 0


def dump():
    r = run(WIN, *HELPER, 'dump')
    if r.returncode:
        return {}
    return {name: bytes.fromhex(value) for name, value in
            (line.split('=', 1) for line in r.stdout.decode().splitlines())}


def wide(text):
    return (text + '\0').encode('utf-16-le')


def copy(data, target='UTF8_STRING'):
    return run(LIN, 'sh', '-c', 'xclip -selection clipboard -target "$1" >/dev/null 2>&1',
               'sh', target, data=data).returncode == 0


def paste(target='UTF8_STRING'):
    return run(LIN, 'xclip', '-selection', 'clipboard', '-o', '-target', target).stdout


def commits():
    log = sp.check_output(['docker', 'logs', SERVER], stderr=sp.STDOUT)
    marker = b' commit channel='
    return [line.partition(marker)[2].split()[0] for line in log.splitlines() if marker in line]


def stored():
    item = run(SERVER, 'cat', DATA + 'text.item').stdout
    payload = item.partition(b'\n')[2][:-4]  # Skip metadata and the CRC-32C trailer.
    text = bytearray()
    while len(payload) >= 4:
        header, = struct.unpack_from('>I', payload)
        if header == 0:
            return text if len(payload) == 4 else None
        end = 4 + (header & 0x7fffffff)
        block, payload = payload[4:end], payload[end:]
        text.extend(zlib.decompress(block, -15) if header >> 31 else block)


def tree(container, root, expected):
    names = run(container, 'find', str(root), '-mindepth', '1', '-printf', '%P\n').stdout
    if set(names.decode().splitlines()) != expected.keys():
        return False
    for name, data in expected.items():
        path = str(root / name)
        if data is None:
            if run(container, 'test', '-d', path).returncode:
                return False
        elif run(container, 'cat', path).stdout != data:
            return False
    return True


def pair(container, *program):
    code = run(SERVER, '/bin-test/sclipd', 'pair').stdout.splitlines()[0]
    return run(container, *program, 'pair', '127.0.0.1:8377', code, container).returncode == 0


run(WIN, 'wineboot', '-u').check_returncode()
run(WIN, 'wineserver', '-p').check_returncode()
test = cli('selftest')
passed = test.stdout.count(b'PASS ')
report(1, test.returncode == 0 and passed >= 9, f'selftest, {passed} checks passed')

# Exercise step 13 before pairing, while the fresh prefix has no config.json.
unpaired = run(WIN, 'timeout', '10', 'wine', '/bin-test/sclipw.exe')
startup_log = run(WIN, 'cat', LOG)
reason = b'cannot load pairing, run sclip pair' in startup_log.stdout
log_size = f'{len(startup_log.stdout)} bytes' if startup_log.returncode == 0 else 'missing'

linux_pair = pair(LIN, '/bin-test/sclip')
sp.run(['docker', 'exec', '-d', LIN, 'dbus-run-session', '--', '/bin-test/sclip', 'agent'], check=True)
win_pair = pair(WIN, *CLI)
gui = sp.Popen(['docker', 'exec', WIN, 'sh', '-c', 'echo $$; exec wine /bin-test/sclipw.exe'],
               stdout=sp.PIPE, stderr=sp.DEVNULL)
pid = gui.stdout.readline().strip().decode()
connected = wait(lambda: b'Connected: true' in cli('status').stdout)
linux_up = wait(lambda: b'Connected: true' in run(LIN, '/bin-test/sclip', 'status').stdout)
second = run(WIN, 'timeout', '5', *CLI, 'agent')
refused = second.returncode == 1 and b'agent is already running' in second.stderr
paired = linux_pair and win_pair and linux_up
report(2, paired and connected and gui.poll() is None and refused,
       f'paired Win/Linux {win_pair}/{linux_pair}, connected {connected}/{linux_up}, second refused {refused}')

counts = [len(commits())]


def sample():
    time.sleep(2)  # Leave time for a reflected copy to commit.
    counts.append(len(commits()))


outgoing = '東京\nПривіт 🐈\nمرحبا\n' * 40
sent = helper('text', (wide(outgoing.replace('\n', '\r\n')) + wide('after NUL')).hex())
received = wait(lambda: paste() == outgoing.encode())
saved = stored() == outgoing.encode()
report(3, sent and saved and received, 'Win32 text to server and X11')
sample()

incoming = 'from Linux\nΑθήνα 🌷\n'
sent = copy(incoming.encode())
received = wait(lambda: dump().get('CF_UNICODETEXT') == wide(incoming.replace('\n', '\r\n')))
report(4, sent and received, 'X11 to CF_UNICODETEXT with CRLF and final NUL')
sample()

single, folder = 'été.bin', '目录'
fixture = {single: b'one\0\xff', folder: None, folder + '/子.txt': b'two\n'}
run(WIN, 'mkdir', '/wine/drive_c/' + folder).check_returncode()
for name, data in fixture.items():
    if data:
        run(WIN, 'tee', '/wine/drive_c/' + name, data=data).check_returncode()
sent = helper('files', '1', 'C:\\' + single, 'C:\\' + folder)


def linux_tree():
    lines = paste('text/uri-list').decode().splitlines()
    paths = [PurePosixPath(unquote(uri[7:])) for uri in lines if uri.startswith('file:///')]
    return (len(paths) == 2 and paths[0].parent == paths[1].parent and
            {p.name for p in paths} == {single, folder} and tree(LIN, paths[0].parent, fixture))


report(5, sent and wait(linux_tree), 'CF_HDROP copy of Unicode file and folder to X11')
sample()

renames = {'a:b.txt': 'a_b.txt', 'a_b.txt': 'a_b (2).txt', 'CON': '_CON', 'nul.txt': '_nul.txt',
           'README': 'README', 'readme': 'readme (2)', 'end.': 'end_'}
run(LIN, 'mkdir', '-p', '/tmp/tree/empty').check_returncode()
expected = {'empty': None}
for name, dest in renames.items():
    expected[dest] = name.encode()
    run(LIN, 'tee', '/tmp/tree/' + name, data=expected[dest]).check_returncode()


def windows_tree():
    formats = dump()
    drop = formats.get('CF_HDROP', b'')
    if drop[:20] != struct.pack('<IiiII', 20, 0, 0, 0, 1) or formats.get('Preferred DropEffect') != b'\1\0\0\0':
        return False
    paths = drop[20:].decode('utf-16-le').split('\0')
    if paths[1:] != ['', '']:
        return False
    path = PureWindowsPath(paths[0])
    return (path.anchor == 'C:\\' and path.name == 'tree' and
            tree(WIN, PurePosixPath('/wine/drive_c', *path.parts[1:]), expected))


sent = copy(b'file:///tmp/tree\r\n', 'text/uri-list')
report(6, sent and wait(windows_tree), 'Windows names, bytes, empty folder, DROPFILES and effect 1')
sample()

before = commits()
ignored = []
for args in [('files', '2', 'C:\\' + single), ('exclude', wide('private A').hex()),
             ('history', wide('private B').hex())]:
    sent = helper(*args)
    time.sleep(.6)
    ignored.append(sent and commits() == before)
report(7, connected and all(ignored), 'Cut and both privacy markers')
report(8, counts == [0, 1, 2, 3, 4] and before == [b'text', b'text', b'files', b'files'],
       f'Echo check, cumulative commits {counts}')

paused = cli('pause').stdout.strip() == b'Paused' and b'Paused: true' in cli('status').stdout
before = commits()
manual = 'manual'
set_text = helper('text', wide(manual).hex())
time.sleep(.4)
unchanged = commits() == before
sent = cli('send').returncode == 0 and stored() == manual.encode()
files = cli('get', 'files').returncode == 0 and windows_tree()
text = cli('get', 'text').returncode == 0 and dump().get('CF_UNICODETEXT') == wide(manual)
resumed = cli('resume').stdout.strip() == b'Resumed' and b'Paused: false' in cli('status').stdout
report(9, paused and set_text and unchanged and sent and files and text and resumed,
       'pause, send, get files, get text and resume')

query = ['wine', 'reg', 'query', r'HKCU\Software\Microsoft\Windows\CurrentVersion\Run', '/v', 'sclip']
installed = cli('install').returncode == 0
value = run(WIN, *query)
quoted = value.returncode == 0 and value.stdout.strip().endswith(br'"Z:\bin-test\sclipw.exe"')
removed = cli('uninstall').returncode == 0 and run(WIN, *query).returncode == 1
report(10, installed and quoted and removed, f'quoted sclipw.exe Run value {quoted}, removed {removed}')

log = run(WIN, 'cat', LOG)
notify = b'PASS popup' in test.stdout and b'ERROR' not in test.stderr
report(11, notify and log.returncode == 0 and not log.stdout,
       f'Shell_NotifyIconW add and popup without logged errors {notify}, agent.log present {log.returncode == 0}')

hold = sp.Popen(['docker', 'exec', WIN, *HELPER, 'hold'], stdout=sp.PIPE, stderr=sp.PIPE)
opened = hold.stdout.readline().strip() == b'open'
sent = copy(b'while locked')
while hold.poll() is None and stored() != b'while locked':
    time.sleep(.02)
overlap = hold.poll() is None
released = hold.wait() == 0
received = wait(lambda: dump().get('CF_UNICODETEXT') == wide('while locked'))
locked = opened and sent and overlap and released
report(12, locked and received, f'Linux text committed during 500 ms lock {locked}, Windows retry')
report(13, unpaired.returncode == 1 and reason,
       f'Missing config.json, sclipw exit {unpaired.returncode}, agent.log {log_size}, reason logged {reason}')

before = commits()
burst = run(WIN, *HELPER, 'burst')
elapsed = burst.stdout.strip()
received = wait(lambda: paste() == b'3')
time.sleep(2)
after = commits()
report(14, burst.returncode == 0 and int(elapsed) <= 10000 and received and stored() == b'3'
       and after == before + [b'text'],
       f'Three clipboard writes in {elapsed.decode()} us, new commits {len(after) - len(before)}, last text on X11 {received}')

sent = helper('slow', wide('held open').hex())
received = wait(lambda: paste() == b'held open')
report(15, sent and received and stored() == b'held open', 'Windows text delivered after 300 ms open')


def stats():
    stat = run(WIN, 'cat', f'/proc/{pid}/stat').stdout.split()
    return int(stat[13]) + int(stat[14]), int(stat[19])


if gui.poll() is not None:
    report(16, False, 'Agent exited before idle measurement')
else:
    time.sleep(2)  # Finish handling the last copy before measuring idle time.
    ticks, threads = stats()
    time.sleep(20)
    end_ticks, end_threads = stats()
    report(16, end_ticks - ticks <= 3 and end_threads == threads,
           f'Idle 20 s, CPU ticks {ticks} to {end_ticks}, threads {threads} to {end_threads}')

apis = run(WIN, *HELPER, 'apis')
missing = ', '.join(apis.stdout.decode().splitlines())
availability = f'missing {missing}' if missing else 'all six functions exported'
report(17, apis.returncode == 0 and connected and gui.poll() is None and log.returncode == 0 and not log.stdout,
       f'netwatch and uptime startup, {availability}')
raise SystemExit(int(failed))
