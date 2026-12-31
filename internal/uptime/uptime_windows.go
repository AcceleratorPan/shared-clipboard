package uptime

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var unbiased = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryUnbiasedInterruptTime")

func total() time.Duration { return windows.DurationSinceBoot() }

func awake() time.Duration {
	var t uint64 // units of 100 ns
	unbiased.Call(uintptr(unsafe.Pointer(&t)))
	return time.Duration(t) * 100
}
