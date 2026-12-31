// Package uptime measures time that includes the computer's sleep. Go's own
// monotonic clock stops during sleep on Linux and macOS.
package uptime

import "time"

// Now returns the time since the computer started, including sleep.
func Now() time.Duration { return total() }

// Slept returns how much of Now the computer slept, to about 20 ms.
func Slept() time.Duration { return total() - awake() }
