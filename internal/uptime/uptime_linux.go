package uptime

import "golang.org/x/sys/unix"

const (
	withSleep    = unix.CLOCK_BOOTTIME
	withoutSleep = unix.CLOCK_MONOTONIC
)
