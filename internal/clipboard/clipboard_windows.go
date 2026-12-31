package clipboard

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cfUnicodeText = 13
	cfHDrop       = 15
	wmUpdate      = 0x031d // WM_CLIPBOARDUPDATE
	wmTimer       = 0x0113
	wmWork        = 0x8000 // WM_APP
	hwndMessage   = ^uintptr(2)
	gmemMoveable  = 2
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	registerClass    = user32.NewProc("RegisterClassW")
	unregisterClass  = user32.NewProc("UnregisterClassW")
	createWindow     = user32.NewProc("CreateWindowExW")
	destroyWindow    = user32.NewProc("DestroyWindow")
	defWindowProc    = user32.NewProc("DefWindowProcW")
	getMessage       = user32.NewProc("GetMessageW")
	dispatchMessage  = user32.NewProc("DispatchMessageW")
	postMessage      = user32.NewProc("PostMessageW")
	setTimer         = user32.NewProc("SetTimer")
	killTimer        = user32.NewProc("KillTimer")
	addListener      = user32.NewProc("AddClipboardFormatListener")
	removeListener   = user32.NewProc("RemoveClipboardFormatListener")
	getSequence      = user32.NewProc("GetClipboardSequenceNumber")
	registerFormat   = user32.NewProc("RegisterClipboardFormatW")
	available        = user32.NewProc("IsClipboardFormatAvailable")
	openClipboard    = user32.NewProc("OpenClipboard")
	closeClipboard   = user32.NewProc("CloseClipboard")
	emptyClipboard   = user32.NewProc("EmptyClipboard")
	getClipboardData = user32.NewProc("GetClipboardData")
	setClipboardData = user32.NewProc("SetClipboardData")

	kernel32     = windows.NewLazySystemDLL("kernel32.dll")
	globalAlloc  = kernel32.NewProc("GlobalAlloc")
	globalFree   = kernel32.NewProc("GlobalFree")
	globalSize   = kernel32.NewProc("GlobalSize")
	globalLock   = kernel32.NewProc("GlobalLock")
	globalUnlock = kernel32.NewProc("GlobalUnlock")
	moveMemory   = kernel32.NewProc("RtlMoveMemory")
	dragQuery    = windows.NewLazySystemDLL("shell32.dll").NewProc("DragQueryFileW")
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

type winClipboard struct {
	hwnd uintptr
	mu   sync.Mutex
	jobs chan func()
	done chan struct{}
	err  error

	watchers                            map[chan struct{}]struct{}
	own                                 uintptr
	dropEffect, exclude, history, cloud uintptr
}

func New() (Clipboard, error) {
	c := &winClipboard{
		jobs: make(chan func(), 1), done: make(chan struct{}),
		watchers: make(map[chan struct{}]struct{}),
	}
	ready := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		c.err = c.loop(ready)
		for ch := range c.watchers {
			close(ch)
		}
		close(c.done)
	}()
	select {
	case <-ready:
		return c, nil
	case <-c.done:
		return nil, c.err
	}
}

func (c *winClipboard) loop(ready chan struct{}) error {
	for id, name := range map[*uintptr]string{
		&c.dropEffect: "Preferred DropEffect",
		&c.exclude:    "ExcludeClipboardContentFromMonitorProcessing",
		&c.history:    "CanIncludeInClipboardHistory",
		&c.cloud:      "CanUploadToCloudClipboard",
	} {
		s, _ := windows.UTF16PtrFromString(name)
		value, _, err := registerFormat.Call(uintptr(unsafe.Pointer(s)))
		if value == 0 {
			return fmt.Errorf("RegisterClipboardFormatW: %w", err)
		}
		*id = value
	}

	name, _ := windows.UTF16PtrFromString(fmt.Sprintf("sclip.clipboard.%d", windows.GetCurrentThreadId()))
	wc := windowClass{proc: defWindowProc.Addr(), name: name}
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &wc.instance); err != nil {
		return err
	}
	if atom, _, err := registerClass.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("RegisterClassW: %w", err)
	}
	defer unregisterClass.Call(uintptr(unsafe.Pointer(name)), uintptr(wc.instance))
	hwnd, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, uintptr(wc.instance), 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW: %w", err)
	}
	defer destroyWindow.Call(hwnd)
	if ok, _, err := addListener.Call(hwnd); ok == 0 {
		return fmt.Errorf("AddClipboardFormatListener: %w", err)
	}
	defer removeListener.Call(hwnd)
	c.hwnd = hwnd
	close(ready)

	// Both updates and jobs are posted, so handle them outside the window procedure.
	var msg message
	var timer, nextID uintptr
	for {
		r, _, err := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) == -1 {
			return fmt.Errorf("GetMessageW: %w", err)
		}
		if r == 0 {
			return nil
		}
		switch {
		case msg.id == wmWork:
			select {
			case job := <-c.jobs:
				if job == nil {
					return nil
				}
				job()
			default:
			}
		case msg.id == wmUpdate:
			if timer != 0 {
				killTimer.Call(hwnd, timer)
				timer = 0
			}
			if seq, _, _ := getSequence.Call(); seq != c.own && len(c.watchers) != 0 {
				// KillTimer leaves already queued messages in place.
				nextID++
				if ok, _, err := setTimer.Call(hwnd, nextID, 15, 0); ok == 0 {
					return fmt.Errorf("SetTimer: %w", err)
				}
				timer = nextID
			}
		case msg.id == wmTimer && uintptr(msg.hwnd) == hwnd && msg.wParam == timer && timer != 0:
			killTimer.Call(hwnd, timer)
			timer = 0
			if seq, _, _ := getSequence.Call(); seq != c.own {
				for ch := range c.watchers {
					select {
					case ch <- struct{}{}:
					default:
					}
				}
			}
		default:
			dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
}

func (c *winClipboard) call(fn func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		return os.ErrClosed
	default:
	}

	result := make(chan error, 1)
	var job func()
	if fn != nil {
		job = func() { result <- fn() }
	}
	c.jobs <- job
	if ok, _, err := postMessage.Call(c.hwnd, wmWork, 0, 0); ok == 0 {
		<-c.jobs
		return fmt.Errorf("PostMessageW: %w", err)
	}
	select {
	case err := <-result:
		return err
	case <-c.done:
		if fn != nil && c.err == nil {
			return os.ErrClosed
		}
		return c.err
	}
}

func (c *winClipboard) Close() error {
	return c.call(nil)
}

func (c *winClipboard) Watch(ctx context.Context) (<-chan struct{}, error) {
	ch := make(chan struct{}, 1)
	err := c.call(func() error {
		c.watchers[ch] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, func() {
		c.call(func() error {
			delete(c.watchers, ch)
			close(ch)
			return nil
		})
	})
	return ch, nil
}

func (c *winClipboard) access(ctx context.Context, write bool, fn func() error) error {
	return c.call(func() (err error) {
		deadline := time.Now().Add(time.Second)
		delay := time.Millisecond
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			ok, _, e := openClipboard.Call(c.hwnd)
			if ok != 0 {
				break
			}
			if time.Now().Add(delay).After(deadline) {
				return fmt.Errorf("OpenClipboard: %w", e)
			}
			time.Sleep(delay)
			delay = min(delay*2, 20*time.Millisecond)
		}
		defer func() {
			if ok, _, e := closeClipboard.Call(); ok == 0 && err == nil {
				err = fmt.Errorf("CloseClipboard: %w", e)
			}
			if write {
				c.own, _, _ = getSequence.Call()
			}
		}()
		if write {
			if ok, _, e := emptyClipboard.Call(); ok == 0 {
				write = false
				return fmt.Errorf("EmptyClipboard: %w", e)
			}
		}
		return fn()
	})
}

func hasFormat(format uintptr) bool {
	ok, _, _ := available.Call(format)
	return ok != 0
}

func readDWORD(format uintptr) ([]byte, error) {
	if !hasFormat(format) {
		return nil, nil
	}
	h, _, err := getClipboardData.Call(format)
	if h == 0 {
		return nil, fmt.Errorf("GetClipboardData: %w", err)
	}
	if size, _, _ := globalSize.Call(h); size < 4 {
		return nil, nil
	}
	p, _, err := globalLock.Call(h)
	if p == 0 {
		return nil, fmt.Errorf("GlobalLock: %w", err)
	}
	data := make([]byte, 4)
	moveMemory.Call(uintptr(unsafe.Pointer(&data[0])), p, 4)
	globalUnlock.Call(h)
	return data, nil
}

func (c *winClipboard) Read(ctx context.Context) (Content, error) {
	var content Content
	err := c.access(ctx, false, func() error {
		if hasFormat(c.exclude) {
			content.Secret = true
			return nil
		}
		for _, format := range []uintptr{c.history, c.cloud} {
			data, err := readDWORD(format)
			if err != nil {
				return err
			}
			if data != nil && binary.LittleEndian.Uint32(data) == 0 {
				content.Secret = true
				return nil
			}
		}
		if hasFormat(cfHDrop) {
			h, _, err := getClipboardData.Call(cfHDrop)
			if h == 0 {
				return fmt.Errorf("GetClipboardData: %w", err)
			}
			count, _, _ := dragQuery.Call(h, 0xffffffff, 0, 0)
			var paths []string
			for i := range count {
				n, _, _ := dragQuery.Call(h, i, 0, 0)
				buf := make([]uint16, n+1)
				if copied, _, _ := dragQuery.Call(h, i, uintptr(unsafe.Pointer(&buf[0])), n+1); copied == 0 {
					return errors.New("DragQueryFileW failed")
				}
				paths = append(paths, windows.UTF16ToString(buf))
			}
			effect, err := readDWORD(c.dropEffect)
			if err != nil {
				return err
			}
			content = Content{Kind: Files, Paths: paths, Cut: isCut(effect)}
		} else if hasFormat(cfUnicodeText) {
			h, _, err := getClipboardData.Call(cfUnicodeText)
			if h == 0 {
				return fmt.Errorf("GetClipboardData: %w", err)
			}
			size, _, _ := globalSize.Call(h)
			p, _, err := globalLock.Call(h)
			if p == 0 {
				return fmt.Errorf("GlobalLock: %w", err)
			}
			// GlobalLock returns a native pointer valid only until GlobalUnlock.
			buf := unsafe.Slice(*(**uint16)(unsafe.Pointer(&p)), size/2)
			text := windows.UTF16ToString(buf)
			globalUnlock.Call(h)
			content = Content{Kind: Text, Text: fromWindowsText(text)}
		}
		return nil
	})
	return content, err
}

func setData(format uintptr, data []byte) error {
	h, _, err := globalAlloc.Call(gmemMoveable, uintptr(len(data)))
	if h == 0 {
		return fmt.Errorf("GlobalAlloc: %w", err)
	}
	p, _, err := globalLock.Call(h)
	if p == 0 {
		globalFree.Call(h)
		return fmt.Errorf("GlobalLock: %w", err)
	}
	moveMemory.Call(p, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	globalUnlock.Call(h)
	if result, _, err := setClipboardData.Call(format, h); result == 0 {
		globalFree.Call(h)
		return fmt.Errorf("SetClipboardData: %w", err)
	}
	return nil
}

func (c *winClipboard) WriteText(text string) error {
	units, _ := windows.UTF16FromString(toWindowsText(text))
	data := unsafe.Slice((*byte)(unsafe.Pointer(&units[0])), len(units)*2)
	return c.access(context.Background(), true, func() error {
		return setData(cfUnicodeText, data)
	})
}

func (c *winClipboard) WriteFiles(paths []string) error {
	data := dropFiles(paths)
	return c.access(context.Background(), true, func() error {
		if err := setData(cfHDrop, data); err != nil {
			return err
		}
		return setData(c.dropEffect, []byte{1, 0, 0, 0})
	})
}
