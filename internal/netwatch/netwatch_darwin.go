package netwatch

import (
	"context"
	"os"
	"sync/atomic"
	"time"
	"unsafe"

	"sclip/internal/uptime"

	"golang.org/x/sys/unix"
)

var (
	woke  = make(chan struct{}, 1)
	slept atomic.Int64
)

func init() { slept.Store(int64(uptime.Slept())) }

// Tick notices that the computer slept since the last Tick. The clipboard
// adapter calls it with its poll, so that this package needs no timer.
func Tick() {
	now := int64(uptime.Slept())
	if now-slept.Swap(now) > int64(2*time.Second) {
		signal(woke)
	}
}

func signal(c chan<- struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func Watch(ctx context.Context) <-chan struct{} {
	changes := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchAddresses(ctx, changes)
	}()
	go func() {
		defer close(changes)
		for {
			select {
			case <-woke:
				signal(changes)
			case <-ctx.Done():
				<-done
				return
			}
		}
	}()
	return changes
}

func watchAddresses(ctx context.Context, changes chan<- struct{}) {
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, 0)
	if err != nil {
		return
	}
	unix.CloseOnExec(fd)
	if unix.SetNonblock(fd, true) != nil {
		unix.Close(fd)
		return
	}
	f := os.NewFile(uintptr(fd), "route")
	defer f.Close()
	stop := context.AfterFunc(ctx, func() { f.Close() })
	defer stop()

	known := newAddresses()
	// Each route socket read returns one message with a common header.
	const typeOffset = int(unsafe.Offsetof(unix.IfaMsghdr{}.Type))
	var buf [8192]byte
	for {
		n, err := f.Read(buf[:])
		if err != nil {
			return
		}
		if n <= typeOffset || (buf[typeOffset] != unix.RTM_NEWADDR && buf[typeOffset] != unix.RTM_DELADDR) {
			continue
		}
		if known.changed() {
			signal(changes)
		}
	}
}
