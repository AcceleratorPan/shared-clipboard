//go:build linux || darwin

package uptime

import (
	"time"

	"golang.org/x/sys/unix"
)

func total() time.Duration { return clock(withSleep) }
func awake() time.Duration { return clock(withoutSleep) }

func clock(id int32) time.Duration {
	var t unix.Timespec
	unix.ClockGettime(id, &t)
	return time.Duration(t.Nano())
}
