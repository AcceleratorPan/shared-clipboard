package notify

import (
	"context"
	"log/slog"
	"os/exec"
	"sync"
	"time"
)

type popup struct{ title, text string }

type macNotifier struct {
	mu      sync.Mutex
	pending chan popup
	done    chan struct{}
}

func New() (Notifier, error) {
	n := &macNotifier{pending: make(chan popup, 1), done: make(chan struct{})}
	go n.run(n.pending)
	return n, nil
}

func (n *macNotifier) Show(title, text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.pending == nil {
		return
	}
	select {
	case <-n.pending:
	default:
	}
	n.pending <- popup{title, text}
}

func (n *macNotifier) run(pending <-chan popup) {
	defer close(n.done)
	for p := range pending {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := exec.CommandContext(ctx, "osascript",
			"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run", p.title, p.text).Run()
		cancel()
		if err != nil {
			slog.Error("show notification", "error", err)
		}
	}
}

func (n *macNotifier) Close() error {
	n.mu.Lock()
	close(n.pending)
	n.pending = nil
	n.mu.Unlock()
	<-n.done
	return nil
}
