package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"sclip/internal/bundle"
	"sclip/internal/client"
	"sclip/internal/clipboard"
	"sclip/internal/proto"
)

func textDigest(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ReplaceAll(text, "\r\n", "\n"))))
}

func incomingText(text, dir string) bool {
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		p := strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(p, "file://") {
			u, err := url.Parse(p)
			if err != nil || u.Host != "" && u.Host != "localhost" {
				return false
			}
			p = u.Path
			if runtime.GOOS == "windows" {
				p = strings.TrimPrefix(p, "/")
			}
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			return false
		}
	}
	return true
}

const (
	disconnected = "Not connected to the server."
	aboveLimit   = "The files are over 20 MB. Run sclip send to share them."
	readFailure  = "Could not read the files."
	replaced     = "A newer copy took its place."
)

type signal struct {
	at    time.Duration
	seq   int64
	reply reply
}

func (a *agent) local(r reply) {
	if a.revoked {
		r.fail(unpaired)
		return
	}
	if r == nil && a.reading != nil {
		// The clipboard changed while it was read for sclip send: read it again for that.
		last := a.reading
		if a.nextRead != nil {
			last = a.nextRead
		}
		r, last.reply = last.reply, nil
	}
	if r == nil && a.Paused {
		return
	}
	at := a.now()
	if a.conn == nil || a.slept()-a.lastSleep > 2*time.Second {
		a.probe()
	}
	a.lastSeq = max(a.lastSeq+1, a.base+at.Microseconds())
	s := &signal{at, a.lastSeq, r}
	if a.reading != nil {
		if a.nextRead != nil {
			a.nextRead.reply.fail(replaced)
		}
		a.nextRead = s
		return
	}
	a.read(s)
}

func (a *agent) pendingCopy() bool {
	select {
	case _, ok := <-a.changes:
		if ok {
			a.local(nil)
		} else {
			a.changes = nil
		}
	default:
	}
	return a.reading != nil || len(a.scanning) != 0
}

func (a *agent) read(s *signal) {
	a.reading = s
	go func() {
		data, err := a.cb.Read(a.ctx)
		a.report(func() {
			a.pendingCopy()
			a.reading = nil
			if next := a.nextRead; next != nil {
				a.nextRead = nil
				s.reply.fail(replaced)
				a.read(next)
				return
			}
			if s.reply == nil && a.Paused {
				return
			}
			if err != nil {
				a.failure(s.reply, "Could not read the clipboard.")
				return
			}
			files := data.Kind == clipboard.Files || len(data.Paths) > 0
			if data.Secret || files && data.Cut || !files && data.Kind != clipboard.Text {
				s.reply.fail("Nothing to share.")
				return
			}
			a.scanning[s] = true
			go a.scan(s, data, files, a.hashing)
		})
	}()
}

type upload struct {
	*signal
	proto.Message
	ctx       context.Context
	cancel    context.CancelFunc
	digest    string
	popup     string
	tree      *bundle.Tree
	data      []byte
	path      string
	ready     bool
	active    bool
	order     int64
	timeouts  int
	failures  int
	waitSince time.Duration
	timer     *time.Timer
	abort     context.CancelFunc
}

func (a *agent) scan(s *signal, data clipboard.Content, files bool, hashing <-chan struct{}) {
	u := &upload{signal: s, waitSince: s.at}
	u.Type, u.Channel, u.ID, u.Seq = proto.TypePut, proto.Text, newID(), s.seq
	var failure string
	if files {
		u.Channel = proto.Files
		limit := int64(proto.AutoLimit)
		if s.reply != nil {
			limit = 0
		}
		t, err := bundle.Scan(a.ctx, data.Paths, limit)
		switch {
		case errors.Is(err, bundle.ErrTooLarge) && limit != 0:
			failure = aboveLimit
		case errors.Is(err, bundle.ErrEmpty):
			failure = "There are no regular files or folders to share."
		case err != nil:
			failure = readFailure
		default:
			u.tree, u.digest = t, t.Digest
			u.Meta = &proto.FilesMeta{Names: t.Names, Count: t.Count, RawSize: t.RawSize}
			u.popup = filesMessage(u.Meta, t.Skipped)
		}
		if hashing != nil && s.reply == nil {
			select {
			case <-hashing:
			case <-a.ctx.Done():
				return
			}
		}
	} else if incomingText(data.Text, a.incoming()) {
		a.report(func() {
			delete(a.scanning, s)
			s.reply.fail("Nothing to share.")
		})
		return
	} else if len(data.Text) > proto.MaxText {
		failure = "The text is over 4 MB."
	} else {
		u.digest = textDigest(data.Text)
		u.popup = textMessage(data.Text)
	}
	a.report(func() {
		delete(a.scanning, s)
		if s.seq < a.accepted[u.Channel] {
			s.reply.fail(replaced)
			return
		}
		if failure != "" {
			a.failure(s.reply, failure)
			return
		}
		old := a.uploads[u.Channel]
		if s.reply == nil && (a.Paused || u.digest == a.synced.digest || old != nil && u.digest == old.digest) {
			return
		}
		if old != nil {
			a.remove(old)
			old.reply.fail(replaced)
		}
		if a.down != nil && a.down.reply == nil {
			a.deferred = a.down.item.Order
			a.cancelDownload()
		}
		a.accepted[u.Channel] = s.seq
		u.ctx, u.cancel = context.WithCancel(a.ctx)
		a.uploads[u.Channel] = u
		go a.prepare(u, data.Text)
	})
}

func (a *agent) prepare(u *upload, text string) {
	var data []byte
	var path string
	var err error
	switch {
	case u.Channel == proto.Text:
		data = bundle.EncodeText(text)
	case u.tree.RawSize <= proto.SmallFiles && u.tree.MaxPayload() <= proto.MaxInline:
		var b bytes.Buffer
		err = u.tree.Pack(u.ctx, &b)
		data = b.Bytes()
	case u.tree.MaxPayload() > proto.MaxFiles:
		var f *os.File
		f, err = os.CreateTemp(filepath.Join(a.cache, "outgoing"), "*")
		if err == nil {
			path = f.Name()
			err = u.tree.Pack(u.ctx, f)
			var n int64
			if err == nil {
				n, err = f.Seek(0, io.SeekCurrent)
			}
			err = errors.Join(err, f.Close())
			if err == nil && n > proto.MaxFiles {
				err = bundle.ErrTooLarge
			}
		}
	}
	if !a.report(func() {
		if u.ctx.Err() != nil {
			if path != "" {
				os.Remove(path)
			}
			return
		}
		u.path, u.data = path, data
		if err != nil {
			a.packFailure(u, err)
			return
		}
		u.ready = true
	}) && path != "" {
		os.Remove(path)
	}
}

func (a *agent) packFailure(u *upload, err error) {
	msg := readFailure
	if errors.Is(err, bundle.ErrChanged) {
		msg = "The files changed while they were being read."
	} else if errors.Is(err, bundle.ErrTooLarge) {
		msg = "The payload is over 189 MB."
	}
	a.remove(u)
	a.failure(u.reply, msg)
}

func (u *upload) reset() {
	if u.timer != nil {
		u.timer.Stop()
		u.timer = nil
	}
	if u.abort != nil {
		u.abort()
		u.abort = nil
	}
	u.active = false
}

func (a *agent) remove(u *upload) {
	delete(a.uploads, u.Channel)
	u.reset()
	u.cancel()
	if u.path != "" {
		os.Remove(u.path)
	}
}

func (a *agent) after(u *upload, delay time.Duration, fn func()) {
	var t *time.Timer
	t = time.AfterFunc(delay, func() {
		a.report(func() {
			if u.timer == t {
				u.timer = nil
				fn()
			}
		})
	})
	u.timer = t
}

func (a *agent) dispatch() {
	for _, u := range a.uploads {
		if u.active {
			continue
		}
		if a.conn == nil {
			if u.timer == nil {
				a.after(u, 5*time.Second-(a.now()-u.waitSince), func() {
					a.remove(u)
					a.offlineChange = true
					if !a.warned {
						a.show("Not shared", disconnected)
						a.warned = true
					}
					u.reply.fail(disconnected)
				})
			}
			continue
		}
		u.reset()
		if !u.ready || a.ping != nil {
			continue
		}
		u.active = true
		if u.data != nil {
			a.queue = append(a.queue, outbound{message: u.Message, copy: u, failures: u.failures})
		} else {
			ctx, cancel := context.WithCancel(u.ctx)
			u.abort = cancel
			go a.putFiles(ctx, a.conn, u)
		}
	}
}

func (a *agent) watchAnswer(u *upload) {
	delay := 3 * time.Second
	if f := a.uploads[proto.Files]; a.down != nil || f != nil && f.data == nil {
		delay = 15 * time.Second // A transfer may fill the line, and must not be cut for this.
	}
	for _, other := range a.uploads { // The answer comes after those to earlier frames.
		delay += time.Duration(len(other.data)) * time.Second / 50000
	}
	a.after(u, delay, func() {
		u.timeouts++
		if u.timeouts == 2 {
			a.remove(u)
			a.failure(u.reply, "The server did not answer.")
		}
		a.reconnect()
	})
}

// outgoing writes the payload of a large copy and tells whether reading the
// files failed, rather than the connection.
type outgoing struct {
	io.Writer
	broken bool
}

func (o *outgoing) Write(p []byte) (int, error) {
	n, err := o.Writer.Write(p)
	o.broken = o.broken || err != nil
	return n, err
}

func (u *upload) write(ctx context.Context, w io.Writer) error {
	if u.path == "" {
		return u.tree.Pack(ctx, w)
	}
	f, err := os.Open(u.path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.CopyBuffer(w, struct{ io.Reader }{f}, make([]byte, 256<<10))
	return err
}

func (a *agent) putFiles(ctx context.Context, conn client.Connection, u *upload) {
	var unreadable atomic.Pointer[error]
	age := func() int64 { return (a.now() - u.at).Microseconds() }
	order, err := a.server.PutFiles(ctx, u.Message, age, func(w io.Writer) error {
		o := &outgoing{Writer: w}
		err := u.write(ctx, o)
		if err != nil && !o.broken {
			unreadable.Store(&err)
		}
		return err
	})
	a.report(func() {
		if ctx.Err() != nil || a.conn != conn {
			return
		}
		var e *client.Error
		switch reason := unreadable.Load(); {
		case err == nil:
			a.done(u, order, nil)
		case errors.As(err, &e):
			a.done(u, 0, &e.Reply)
		case reason != nil:
			a.packFailure(u, *reason)
		default:
			a.retryFiles(u)
		}
	})
}

func (a *agent) retryFiles(u *upload) {
	u.reset()
	u.failures++
	if u.failures > 3 {
		a.remove(u)
		a.failure(u.reply, "The server could not be reached.")
	} else if u.failures > 1 {
		u.active = true
		a.after(u, time.Duration(u.failures-1)*time.Second, func() { u.active = false })
	}
}

func (a *agent) record(seq, order int64) {
	if seq > a.Seq || order > a.Handled {
		a.Seq = max(a.Seq, seq)
		a.Handled = max(a.Handled, order)
		a.save()
	}
}

func (a *agent) failure(r reply, msg string) {
	if a.conn == nil {
		a.offlineChange = true
	}
	a.show("Not shared", msg)
	r.fail(msg)
}

func (a *agent) done(u *upload, order int64, e *proto.Error) {
	if e == nil {
		a.remove(u)
		if order >= max(a.syncedAt, a.latest()) {
			a.synced = syncedItem{u.digest, u.Channel, order}
			a.syncedAt = order
		}
		a.show("Copied to shared clipboard", u.popup)
		u.reply.ok(u.popup)
		a.record(u.Seq, order)
		return
	}
	a.record(u.Seq, 0)
	if e.Status == 401 {
		a.unauthorized(&client.Error{Reply: *e})
		return
	}
	if e.Status >= 500 && e.Status < 600 {
		if u.data == nil {
			a.retryFiles(u)
			return
		}
		u.reset()
		u.failures++
		if u.failures < 3 {
			return
		}
	}
	a.remove(u)
	msg := e.Error
	if e.Status == 409 {
		if e.DeviceID == a.cfg.DeviceID {
			u.reply.fail(replaced)
			return
		}
		msg = "A newer copy from " + clean(e.DeviceName) + " took its place."
	}
	a.failure(u.reply, msg)
}
