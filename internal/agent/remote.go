package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sclip/internal/bundle"
	"sclip/internal/client"
	"sclip/internal/clipboard"
	"sclip/internal/proto"
)

type download struct {
	ctx       context.Context
	cancel    context.CancelFunc
	ch        proto.Channel
	item      *proto.Item
	reply     reply
	id        string
	got       *received
	retries   int
	timer     *time.Timer
	exhausted bool
}

type received struct {
	clipboard.Content
	dir     string
	digest  string
	renamed int
}

func (g *received) discard() {
	if g.dir != "" {
		os.RemoveAll(g.dir)
		os.Remove(g.dir + ".part")
	}
}

func (a *agent) cancelDownload() {
	if d := a.down; d != nil {
		d.cancel()
		if d.timer != nil {
			d.timer.Stop()
		}
		if d.got != nil {
			d.got.discard()
		}
		d.reply.fail("Download cancelled.")
		a.down = nil
	}
}

func (a *agent) get(ch proto.Channel, r reply) {
	if a.conn == nil {
		r.fail(disconnected)
		return
	}
	a.cancelDownload()
	ctx, cancel := context.WithCancel(a.ctx)
	a.down = &download{ctx: ctx, cancel: cancel, ch: ch, reply: r}
	a.requestItem(a.down)
}

func (a *agent) requestItem(d *download) {
	d.id = newID()
	a.enqueue(proto.Message{Type: proto.TypeGet, ID: d.id, Channel: d.ch})
}

func (a *agent) watchGet(d *download, id string, delay time.Duration) {
	d.timer = time.AfterFunc(delay, func() {
		a.report(func() {
			if a.down != d || d.id != id {
				return
			}
			if left := proto.FrameTimeout - time.Since(a.conn.Heard()); left > 0 {
				a.watchGet(d, id, left)
				return
			}
			d.id = ""
			a.failed(d, context.DeadlineExceeded)
		})
	})
}

func (a *agent) answer(m proto.Message, data []byte) {
	d := a.down
	if d == nil || d.id != m.ID {
		return
	}
	d.id = ""
	if d.timer != nil {
		d.timer.Stop()
	}
	if m.Error != nil {
		a.failed(d, &client.Error{Reply: *m.Error})
		return
	}
	if d.reply == nil && d.item.Order != m.Item.Order {
		// The response can precede the state announcing a replacement.
		d.exhausted = true
		return
	}
	d.item = m.Item
	a.receive(d, data)
}

func (a *agent) remote() {
	if !a.fresh || a.Paused || a.down != nil && a.down.reply != nil {
		return
	}
	latest := a.latest()
	ch := proto.Text
	if f := a.current.Files; f != nil && f.Order == latest {
		ch = proto.Files
	}
	item := a.item(ch)
	if i := a.current.Incoming; i != nil && i.DeviceID != a.cfg.DeviceID &&
		i.Order > latest && i.Order > a.Handled {
		ch, item = proto.Files, i
		if i.RawSize > proto.AutoLimit {
			item = nil
		}
	}
	if item != nil && (item.Order <= a.Handled || item.DeviceID == a.cfg.DeviceID) {
		item = nil
	}
	if a.down != nil && (item == nil || item.Order != a.down.item.Order) {
		a.cancelDownload()
	}
	if item == nil {
		return
	}
	wait := a.pendingCopy()
	for _, u := range a.uploads {
		if u.order == 0 {
			wait = true
		}
	}
	if a.down != nil {
		if !wait && a.down.got != nil {
			a.apply(a.down)
		}
		return
	}
	if ch == proto.Files && item.RawSize > proto.AutoLimit {
		if !wait {
			a.advance(item.Order)
			a.show("Files ready on shared clipboard", filesMessage(item.FilesMeta, 0)+". Run sclip get files.")
		}
		return
	}
	if wait && (item != a.current.Incoming && item.Size <= proto.MaxInline || item.Order == a.deferred) {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.down = &download{ctx: ctx, cancel: cancel, ch: ch, item: item}
	a.fetch(a.down)
}

func (a *agent) fetch(d *download) {
	if d.ch == proto.Files && (d.item.Size == 0 || d.item.Size > proto.MaxInline || d.item.RawSize > proto.SmallFiles) {
		a.receive(d, nil)
	} else if payload := a.payloads[d.ch]; payload != nil {
		a.receive(d, payload)
	} else {
		a.requestItem(d)
	}
}

func (a *agent) receive(d *download, data []byte) {
	go func() {
		var got received
		var err error
		if d.ch == proto.Text {
			got.Text, err = bundle.DecodeText(data, proto.MaxText)
			got.digest = textDigest(got.Text)
		} else {
			err = a.unpack(d, data, &got)
		}
		if err != nil {
			got.discard()
		}
		if !a.report(func() {
			if a.down != d {
				got.discard()
			} else if err != nil {
				a.failed(d, err)
			} else {
				d.got = &got
				if d.reply != nil {
					a.apply(d)
				}
			}
		}) {
			got.discard()
		}
	}()
}

func (a *agent) unpack(d *download, data []byte, got *received) error {
	var src io.Reader = bytes.NewReader(data)
	if len(data) == 0 {
		body, err := a.server.GetFiles(d.ctx, d.item.Order)
		if err != nil {
			return err
		}
		defer body.Close()
		src = body
	}
	part, err := os.CreateTemp(a.incoming(), "item-*.part")
	if err != nil {
		return err
	}
	part.Close()
	got.dir = strings.TrimSuffix(part.Name(), ".part")
	if err := os.Mkdir(got.dir, 0700); err != nil {
		return err
	}
	got.Paths, got.renamed, err = bundle.Unpack(d.ctx, src, got.dir, d.item.RawSize, runtime.GOOS)
	if err != nil {
		return err
	}
	return os.Remove(got.dir + ".part")
}

func (a *agent) failed(d *download, err error) {
	if a.unauthorized(err) {
		return
	}
	if d.reply != nil {
		d.cancel()
		a.down = nil
		d.reply.fail("Download failed.")
		return
	}
	if !errors.Is(err, context.Canceled) {
		log.Print("could not receive an item")
	}
	if d.retries == 3 {
		d.exhausted = true
		return
	}
	delay := 500 * time.Millisecond << d.retries
	d.retries++
	d.timer = time.AfterFunc(delay, func() {
		a.report(func() {
			if a.down == d {
				a.fetch(d)
			}
		})
	})
}

func (a *agent) apply(d *download) {
	got := d.got
	var err error
	if d.ch == proto.Files {
		err = a.cb.WriteFiles(got.Paths)
	} else {
		err = a.cb.WriteText(got.Text)
	}
	if err != nil {
		got.discard()
		d.got = nil
		a.failed(d, err)
		return
	}
	a.down = nil
	d.cancel()
	a.synced = syncedItem{got.digest, d.ch, d.item.Order}
	a.syncedAt = max(d.item.Order, a.latest())
	if d.ch == proto.Files {
		done := make(chan struct{})
		a.hashing = done
		go func() {
			tree, err := bundle.Scan(a.ctx, got.Paths, 0)
			a.report(func() {
				if a.hashing == done {
					a.hashing = nil
					if err == nil && a.synced.order == d.item.Order {
						a.synced.digest = tree.Digest
					}
				}
				close(done)
			})
		}()
		cleanup(a.incoming())
	}
	delete(a.payloads, d.ch)
	a.advance(d.item.Order)
	if got.renamed == 1 {
		a.show("Files received", "1 name was changed because this system does not allow it.")
	} else if got.renamed > 1 {
		a.show("Files received", fmt.Sprintf("%d names were changed because this system does not allow them.", got.renamed))
	}
	d.reply.ok("Copied " + string(d.ch) + " to the clipboard.")
}

func startup(cache string) {
	out := filepath.Join(cache, "outgoing")
	entries, _ := os.ReadDir(out)
	for _, entry := range entries {
		if !entry.IsDir() {
			os.Remove(filepath.Join(out, entry.Name()))
		}
	}
	dir := filepath.Join(cache, "incoming")
	entries, _ = os.ReadDir(dir)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if name, ok := strings.CutSuffix(entry.Name(), ".part"); ok && filepath.IsLocal(name) && name != "." {
			os.RemoveAll(filepath.Join(dir, name))
			os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
	cleanup(dir)
}

func cleanup(dir string) {
	entries, _ := os.ReadDir(dir)
	var newest string
	var latest time.Time
	var old []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(latest) {
			newest, latest = entry.Name(), info.ModTime()
		}
		if time.Since(info.ModTime()) > 10*time.Minute {
			old = append(old, entry.Name())
		}
	}
	for _, name := range old {
		if name != newest {
			os.RemoveAll(filepath.Join(dir, name))
		}
	}
}
