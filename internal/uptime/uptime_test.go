package uptime

import (
	"testing"
	"time"
)

func TestClocks(t *testing.T) {
	now, slept := Now(), Slept()
	time.Sleep(50 * time.Millisecond)
	if d := Now() - now; d < 50*time.Millisecond || d > 5*time.Second {
		t.Fatal(d)
	}
	if d := Slept() - slept; slept < -time.Second || d < -30*time.Millisecond || d > 30*time.Millisecond {
		t.Fatal(slept, d)
	}
}
