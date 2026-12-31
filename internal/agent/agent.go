package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"path/filepath"
	"time"

	"sclip/internal/client"
	"sclip/internal/clipboard"
	"sclip/internal/notify"
	"sclip/internal/proto"
)

type server interface {
	Connect(context.Context, int64, bool) (client.Connection, error)
	PutFiles(context.Context, proto.Message, func() int64, func(io.Writer) error) (int64, error)
	GetFiles(context.Context, int64) (io.ReadCloser, error)
}

type state struct {
	Handled int64 `json:"handled"`
	Seq     int64 `json:"seq"`
	Paused  bool  `json:"paused"`
}

type syncedItem struct {
	digest string
	ch     proto.Channel
	order  int64
}

type agent struct {
	state
	cfg       client.Config
	statePath string
	cache     string
	cb        clipboard.Clipboard
	pop       notify.Notifier
	server    server
	now       func() time.Duration
	slept     func() time.Duration
	network   <-chan struct{}

	ctx     context.Context
	stop    context.CancelFunc
	results chan func()
	changes <-chan struct{}

	conn      client.Connection
	since     time.Duration // when conn was made
	dial      *dial
	retry     <-chan time.Time
	delay     time.Duration
	lastSleep time.Duration
	ping      <-chan time.Time
	before    time.Time
	queue     []outbound
	writing   bool

	revoked, warned, offlineChange bool
	fresh                          bool
	current                        proto.State
	payloads                       map[proto.Channel][]byte
	synced                         syncedItem
	syncedAt                       int64
	hashing                        chan struct{}
	base, lastSeq                  int64
	reading, nextRead              *signal
	scanning                       map[*signal]bool
	accepted                       map[proto.Channel]int64
	uploads                        map[proto.Channel]*upload
	down                           *download
	deferred                       int64
}

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (a *agent) incoming() string { return filepath.Join(a.cache, "incoming") }

func (a *agent) show(title, body string) {
	if a.pop != nil {
		a.pop.Show(title, body)
	}
}

func (a *agent) save() {
	if err := saveJSON(a.statePath, a.state); err != nil {
		log.Print("could not save agent state")
	}
}

func (a *agent) advance(order int64) {
	if order > a.Handled {
		a.Handled = order
		a.save()
	}
}

func (a *agent) run(ctx context.Context, commands <-chan command) error {
	a.ctx, a.stop = context.WithCancel(ctx)
	defer a.stop()
	a.results = make(chan func())
	a.scanning = make(map[*signal]bool)
	a.uploads = make(map[proto.Channel]*upload)
	a.accepted = make(map[proto.Channel]int64)
	a.payloads = make(map[proto.Channel][]byte)
	a.lastSeq = a.Seq
	a.base = max(time.Now().UnixMicro(), a.Seq) - a.now().Microseconds()
	a.delay = time.Second
	startup(a.cache)
	var err error
	a.changes, err = a.cb.Watch(a.ctx)
	if err != nil {
		return err
	}
	a.connect()
	reports := a.results
	for {
		select {
		case <-ctx.Done():
			a.shutdown("Agent stopped.")
			return nil
		case _, ok := <-a.changes:
			if ok {
				a.local(nil)
			} else {
				a.changes = nil
			}
		case result := <-reports:
			result()
			if a.revoked {
				reports = nil
			}
		case <-a.retry:
			a.connect()
		case _, ok := <-a.network:
			if ok {
				a.drop()
				a.probe()
			} else {
				a.network = nil
			}
		case <-a.ping:
			a.ping = nil
			if !a.conn.Heard().After(a.before) {
				a.reconnect()
			} else {
				a.lastSleep = a.slept()
			}
		case cmd := <-commands:
			if cmd.action == "paired" {
				a.shutdown("Pairing changed.")
				a.Handled = 0
				a.save()
				cmd.reply.ok("Paired")
				return nil
			}
			a.control(cmd)
		}
		a.dispatch()
		a.remote()
		a.flush()
	}
}

func (a *agent) report(fn func()) bool {
	select {
	case a.results <- fn:
		return true
	case <-a.ctx.Done():
		return false
	}
}

func (a *agent) shutdown(reason string) {
	a.stop()
	if a.conn != nil {
		a.conn.Close()
		a.conn = nil
	}
	a.ping, a.retry, a.changes = nil, nil, nil
	a.fresh = false
	a.cancelDownload()
	for _, u := range a.uploads {
		a.remove(u)
		u.reply.fail(reason)
	}
	for s := range a.scanning {
		s.reply.fail(reason)
	}
	clear(a.scanning)
	for _, s := range []*signal{a.reading, a.nextRead} {
		if s != nil {
			s.reply.fail(reason)
		}
	}
	a.reading, a.nextRead = nil, nil
}

const unpaired = "This device is no longer paired. Run sclip pair."

func (a *agent) unauthorized(err error) bool {
	var e *client.Error
	if !errors.As(err, &e) || e.Reply.Status != 401 {
		return false
	}
	if !a.revoked {
		a.revoked = true
		a.shutdown(unpaired)
		a.show("Not shared", unpaired)
	}
	return true
}

func (a *agent) item(ch proto.Channel) *proto.Item {
	if ch == proto.Text {
		return a.current.Text
	}
	return a.current.Files
}

func (a *agent) latest() int64 {
	var n int64
	if t := a.current.Text; t != nil {
		n = t.Order
	}
	if f := a.current.Files; f != nil {
		n = max(n, f.Order)
	}
	return n
}
