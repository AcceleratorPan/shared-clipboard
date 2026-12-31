"""Run inside the desktop container's private D-Bus session."""
import os
import re
import subprocess
import sys
import threading

import dbus.service
from dbus.mainloop.glib import DBusGMainLoop
from gi.repository import GLib

interface = 'org.freedesktop.Notifications'


class Notifications(dbus.service.Object):
    count = 0

    @dbus.service.method(interface, in_signature='susssasa{sv}i', out_signature='u')
    def Notify(self, app, replaces, icon, title, body, actions, hints, timeout):
        self.count += 1
        return replaces or 1


x = subprocess.Popen(['Xvfb', '-displayfd', '1', '-nolisten', 'tcp', '-noreset'],
                     stdout=subprocess.PIPE)
os.environ['DISPLAY'] = ':' + x.stdout.readline().decode().strip()
DBusGMainLoop(set_as_default=True)
name = dbus.service.BusName(interface, bus=dbus.SessionBus())
service = Notifications(name, '/org/freedesktop/Notifications')
threading.Thread(target=GLib.MainLoop().run, daemon=True).start()
check = subprocess.Popen(['/bin-test/sclip-check', *sys.argv[1:]], stdout=subprocess.PIPE, text=True)
expected = None
for line in check.stdout:
    print(line, end='', flush=True)
    match = re.search(r'saw (\d+) expected popups', line)
    if match:
        expected = int(match[1])
print(f'Notify calls: {service.count}, expected {expected}')
sys.exit(check.wait() or int(service.count != expected))
