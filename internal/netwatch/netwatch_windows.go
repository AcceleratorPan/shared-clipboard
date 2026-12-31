package netwatch

import (
	"context"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	deviceNotifyCallback  = 2
	pbtApmResumeAutomatic = 0x12
)

var (
	ipHelper             = windows.NewLazySystemDLL("iphlpapi.dll")
	notifyAddrChange     = ipHelper.NewProc("NotifyAddrChange")
	cancelIPChangeNotify = ipHelper.NewProc("CancelIPChangeNotify")
	power                = windows.NewLazySystemDLL("powrprof.dll")
	registerPower        = power.NewProc("PowerRegisterSuspendResumeNotification")
	unregisterPower      = power.NewProc("PowerUnregisterSuspendResumeNotification")

	// The callback is permanent. Each subscription supplies its own event handle.
	resumeCallback = windows.NewCallback(func(event windows.Handle, kind uint32, setting uintptr) uintptr {
		if kind == pbtApmResumeAutomatic {
			windows.SetEvent(event)
		}
		return 0
	})
)

type deviceNotifySubscribeParameters struct {
	callback uintptr
	context  windows.Handle
}

func Watch(ctx context.Context) <-chan struct{} {
	changes := make(chan struct{}, 1)
	stop, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		context.AfterFunc(ctx, func() { close(changes) })
		return changes
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		listen(stop, changes)
	}()
	go func() {
		<-ctx.Done()
		windows.SetEvent(stop)
		<-done
		windows.CloseHandle(stop)
		close(changes)
	}()
	return changes
}

func listen(stop windows.Handle, changes chan<- struct{}) {
	events := []windows.Handle{stop}
	wake, err := windows.CreateEvent(nil, 0, 0, nil)
	if err == nil {
		defer windows.CloseHandle(wake)
		if registerPower.Find() == nil && unregisterPower.Find() == nil {
			params := deviceNotifySubscribeParameters{resumeCallback, wake}
			var registration windows.Handle
			status, _, _ := registerPower.Call(deviceNotifyCallback, uintptr(unsafe.Pointer(&params)), uintptr(unsafe.Pointer(&registration)))
			if status == 0 {
				defer unregisterPower.Call(uintptr(registration))
				events = append(events, wake)
			}
		}
	}

	addr, err := windows.CreateEvent(nil, 1, 0, nil)
	var ov windows.Overlapped
	var handle windows.Handle // NotifyAddrChange owns this handle.
	arm := func() bool {
		ov = windows.Overlapped{HEvent: addr}
		status, _, _ := notifyAddrChange.Call(uintptr(unsafe.Pointer(&handle)), uintptr(unsafe.Pointer(&ov)))
		return status == uintptr(windows.ERROR_IO_PENDING)
	}
	pending := false
	var known *addresses
	if err == nil {
		defer windows.CloseHandle(addr)
		if notifyAddrChange.Find() == nil && cancelIPChangeNotify.Find() == nil && arm() {
			known = newAddresses()
			events = append(events, addr)
			pending = true
		}
	}

	for len(events) > 1 {
		index, err := windows.WaitForMultipleObjects(events, false, windows.INFINITE)
		if err != nil || index == windows.WAIT_OBJECT_0 {
			if pending {
				cancelIPChangeNotify.Call(uintptr(unsafe.Pointer(&ov)))
				// Keep the OVERLAPPED and its event alive through cancellation.
				var transferred uint32
				windows.GetOverlappedResult(handle, &ov, &transferred, true)
			}
			return
		}
		if events[index-windows.WAIT_OBJECT_0] == addr {
			windows.ResetEvent(addr)
			pending = arm()
			if !pending {
				events = events[:len(events)-1]
			}
			if !known.changed() {
				continue
			}
		}
		select {
		case changes <- struct{}{}:
		default:
		}
	}
}
