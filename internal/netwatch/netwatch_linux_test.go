package netwatch

import (
	"context"
	"testing"
	"time"
)

func TestWatchCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	changes := Watch(ctx)
	cancel()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-changes:
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("listeners did not stop after cancellation")
		}
	}
}
