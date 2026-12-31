package notify

import (
	"context"
	"html"
	"log"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

type popup struct{ title, text string }

type notifier struct {
	bus   *dbus.Conn
	mu    sync.Mutex
	queue chan popup
}

func New() (Notifier, error) {
	bus, err := dbus.SessionBusPrivateNoAutoStartup()
	if err != nil {
		return nil, err
	}
	if err = bus.Auth(nil); err == nil {
		err = bus.Hello()
	}
	if err != nil {
		bus.Close()
		return nil, err
	}
	n := &notifier{bus: bus, queue: make(chan popup, 1)}
	go n.send()
	return n, nil
}

func (n *notifier) Show(title, text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	select {
	case <-n.queue:
	default:
	}
	n.queue <- popup{title, text}
}

func (n *notifier) send() {
	const name = "org.freedesktop.Notifications"
	obj := n.bus.Object(name, "/org/freedesktop/Notifications")
	var id uint32
	for {
		select {
		case <-n.bus.Context().Done():
			return
		case p := <-n.queue:
			ctx, cancel := context.WithTimeout(n.bus.Context(), 5*time.Second)
			err := obj.CallWithContext(ctx, name+".Notify", 0, "sclip", id, "", p.title,
				html.EscapeString(p.text), []string{}, map[string]dbus.Variant{}, int32(-1)).Store(&id)
			cancel()
			if err != nil {
				log.Print("sclip: popup failed: ", err)
			}
		}
	}
}

func (n *notifier) Close() error { return n.bus.Close() }
