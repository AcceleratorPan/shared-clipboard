package notify

import (
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	nimAdd    = 0
	nimModify = 1
	nimDelete = 2
	nifIcon   = 2
	nifTip    = 4
	nifInfo   = 0x10
	wmPopup   = 0x8000
	wmStop    = 0x8001
)

var (
	user32          = windows.NewLazySystemDLL("user32.dll")
	registerClass   = user32.NewProc("RegisterClassW")
	unregisterClass = user32.NewProc("UnregisterClassW")
	createWindow    = user32.NewProc("CreateWindowExW")
	destroyWindow   = user32.NewProc("DestroyWindow")
	defWindowProc   = user32.NewProc("DefWindowProcW")
	getMessage      = user32.NewProc("GetMessageW")
	dispatchMessage = user32.NewProc("DispatchMessageW")
	postMessage     = user32.NewProc("PostMessageW")
	registerMessage = user32.NewProc("RegisterWindowMessageW")
	loadIcon        = user32.NewProc("LoadIconW")
	shellNotifyIcon = windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW")
)

type windowClass struct {
	style                    uint32
	proc                     uintptr
	classExtra, windowExtra  int32
	instance                 windows.Handle
	icon, cursor, background windows.Handle
	menu, name               *uint16
}

type message struct {
	hwnd           windows.HWND
	id             uint32
	wParam, lParam uintptr
	time           uint32
	x, y           int32
	private        uint32
}

type notifyIconDataW struct {
	cbSize              uint32
	hwnd                windows.HWND
	id, flags, callback uint32
	icon                windows.Handle
	tip                 [128]uint16
	state, stateMask    uint32
	info                [256]uint16
	timeoutOrVersion    uint32
	infoTitle           [64]uint16
	infoFlags           uint32
	guid                windows.GUID
	balloonIcon         windows.Handle
}

type popup struct{ title, text string }

type winNotifier struct {
	mu      sync.Mutex
	hwnd    uintptr
	pending *popup
	done    chan struct{}
}

func notifyIcon(hwnd uintptr, action uintptr, p *popup) {
	data := notifyIconDataW{hwnd: windows.HWND(hwnd), id: 1}
	data.cbSize = uint32(unsafe.Sizeof(data))
	switch action {
	case nimAdd:
		icon, _, err := loadIcon.Call(0, 32516) // IDI_INFORMATION, shared system icon
		if icon == 0 {
			slog.Error("LoadIconW", "error", err)
			return
		}
		data.icon = windows.Handle(icon)
		data.flags = nifIcon | nifTip
		copy(data.tip[:], truncate("sclip", len(data.tip)-1))
	case nimModify:
		data.flags = nifInfo
		data.infoFlags = 1 // NIIF_INFO
		copy(data.infoTitle[:], truncate(p.title, len(data.infoTitle)-1))
		copy(data.info[:], truncate(p.text, len(data.info)-1))
	}
	if ok, _, _ := shellNotifyIcon.Call(action, uintptr(unsafe.Pointer(&data))); ok == 0 {
		slog.Error("Shell_NotifyIconW failed", "action", action)
	}
}

// Go callbacks live for the process lifetime. Share one across windows.
var trayProc = sync.OnceValues(func() (uintptr, error) {
	name, _ := windows.UTF16PtrFromString("TaskbarCreated")
	created, _, err := registerMessage.Call(uintptr(unsafe.Pointer(name)))
	if created == 0 {
		return 0, fmt.Errorf("RegisterWindowMessageW: %w", err)
	}
	return windows.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
		if msg == created {
			notifyIcon(hwnd, nimAdd, nil)
			return 0
		}
		r, _, _ := defWindowProc.Call(hwnd, msg, wParam, lParam)
		return r
	}), nil
})

func New() (Notifier, error) {
	n := &winNotifier{done: make(chan struct{})}
	ready := make(chan error)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(n.done)
		if err := n.run(ready); err != nil {
			slog.Error("start notification window", "error", err)
			ready <- err
		}
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return n, nil
}

func (n *winNotifier) run(ready chan<- error) error {
	proc, err := trayProc()
	if err != nil {
		return err
	}
	name, _ := windows.UTF16PtrFromString(fmt.Sprintf("sclip.tray.%d", windows.GetCurrentThreadId()))
	wc := windowClass{proc: proc, name: name}
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &wc.instance); err != nil {
		return err
	}
	if atom, _, err := registerClass.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("RegisterClassW: %w", err)
	}
	defer unregisterClass.Call(uintptr(unsafe.Pointer(name)), uintptr(wc.instance))
	// A hidden top-level window receives the TaskbarCreated broadcast.
	hwnd, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, 0, 0, uintptr(wc.instance), 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW: %w", err)
	}
	defer destroyWindow.Call(hwnd)
	notifyIcon(hwnd, nimAdd, nil)
	defer notifyIcon(hwnd, nimDelete, nil)
	n.hwnd = hwnd
	ready <- nil

	var msg message
	for {
		r, _, err := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) == -1 {
			slog.Error("GetMessageW", "error", err)
			return nil
		}
		if r == 0 || msg.id == wmStop {
			return nil
		}
		if msg.id == wmPopup {
			n.mu.Lock()
			p := n.pending
			n.pending = nil
			n.mu.Unlock()
			if p != nil {
				notifyIcon(hwnd, nimModify, p)
			}
		} else {
			dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
}

func (n *winNotifier) Show(title, text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.hwnd == 0 {
		return
	}
	queued := n.pending != nil
	n.pending = &popup{title, text}
	if !queued {
		if ok, _, err := postMessage.Call(n.hwnd, wmPopup, 0, 0); ok == 0 {
			n.pending = nil
			slog.Error("queue notification", "error", err)
		}
	}
}

func (n *winNotifier) Close() error {
	n.mu.Lock()
	if ok, _, err := postMessage.Call(n.hwnd, wmStop, 0, 0); ok == 0 {
		n.mu.Unlock()
		slog.Error("stop notification window", "error", err)
		return err
	}
	n.hwnd = 0
	n.mu.Unlock()
	<-n.done
	return nil
}
