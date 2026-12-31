"""Serve the non-MIME KDE target directly on GTK's focused Wayland connection."""
import ctypes as c
import os

gtk = c.CDLL('libgtk-4.so.1')
wl = c.CDLL('libwayland-client.so.0')
ptr = c.c_void_p
gtk.gdk_wayland_display_get_wl_display.restype = ptr
gtk.gdk_wayland_seat_get_wl_seat.restype = ptr
new = wl.wl_proxy_marshal_constructor
new.argtypes = [ptr, c.c_uint, ptr]
new.restype = ptr
send = wl.wl_proxy_marshal
send.argtypes = [ptr, c.c_uint]
send.restype = None
listen = wl.wl_proxy_add_dispatcher
listen.argtypes = [ptr, ptr, ptr, ptr, ptr]


def interface(name):
    return c.byref(c.c_byte.in_dll(wl, name + '_interface'))


# A wl_argument is a union of 32-bit scalars and pointers.
class Arg(c.Union):
    _fields_ = [('s', c.c_char_p), ('n', c.c_int), ('u', c.c_uint)]


callback = c.CFUNCTYPE(c.c_int, ptr, ptr, c.c_uint, ptr, c.POINTER(Arg))


def offer(display, data, session, wait):
    connection = ptr(gtk.gdk_wayland_display_get_wl_display(ptr(hash(display))))
    seat = ptr(gtk.gdk_wayland_seat_get_wl_seat(ptr(hash(display.get_default_seat()))))
    registry = new(connection, 1, interface('wl_registry'), None)
    keyboard = new(seat, 1, interface('wl_keyboard'), None)
    manager = serial = None

    @callback
    def dispatch(_, proxy, opcode, message, args):
        nonlocal manager, serial
        if proxy == registry and opcode == 0 and args[1].s == b'wl_data_device_manager':
            manager = new(registry, 0, interface('wl_data_device_manager'),
                          args[0].u, args[1].s, 1, None)
        elif proxy == keyboard:
            if opcode == 0:  # keymap
                os.close(args[1].n)
            elif opcode == 3:  # key
                serial = args[0].u
        elif proxy == source and opcode == 1:  # wl_data_source.send
            with os.fdopen(args[1].n, 'wb') as pipe:
                pipe.write(data[args[0].s.decode()])
        return 0

    source = None
    listen(registry, dispatch, None, None, None)
    listen(keyboard, dispatch, None, None, None)
    display.sync()
    session.NotifyKeyboardKeycode('(ub)', 88, True)
    assert wait(lambda: serial is not None), "no Wayland key event"
    session.NotifyKeyboardKeycode('(ub)', 88, False)
    device = new(manager, 1, interface('wl_data_device'), None, seat)
    source = new(manager, 0, interface('wl_data_source'), None)
    listen(source, dispatch, None, None, None)
    for target in data:
        send(source, 0, target.encode())
    send(device, 1, ptr(source), serial)
    display.sync()
    return dispatch  # Keep the native callbacks alive.
