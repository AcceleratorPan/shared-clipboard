package clipboard

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	x "github.com/jezek/xgb/xproto"
)

const (
	gnome      = "x-special/gnome-copied-files"
	uriList    = "text/uri-list"
	kdeCut     = "application/x-kde-cutselection"
	secret     = "x-kde-passwordManagerHint"
	utf8String = "UTF8_STRING"
	plainUTF8  = "text/plain;charset=utf-8"
)

var ownerChanged = errors.New("X11 clipboard owner changed")

type selectionRead struct {
	*display
	when x.Timestamp
	last x.GetSelectionOwnerCookie
}

func (c *clipboard) Read(ctx context.Context) (Content, error) {
	var content Content
	err := c.do(ctx, func(d *display) error {
		d.requestTime()
		ownerRequest := x.GetSelectionOwner(d.Conn, d.atoms["CLIPBOARD"])
		if d.props == nil {
			if err := d.internProperties(); err != nil {
				return err
			}
		}
		// The time event also drains owner changes preceding this read.
		when, err := d.timestamp(ctx)
		if err != nil {
			return err
		}
		owner, err := ownerRequest.Reply()
		if err != nil || owner.Owner == 0 {
			return err
		}
		r := selectionRead{display: d, when: when}
		item, err := r.read(ctx)
		if err != nil {
			d.abandon()
			return err
		}
		if r.last.Cookie == nil {
			r.last = x.GetSelectionOwner(d.Conn, d.atoms["CLIPBOARD"])
		}
		current, err := r.last.Reply()
		if err != nil {
			return err
		}
		if current.Owner != owner.Owner {
			return ownerChanged
		}
		content = item
		return nil
	})
	return content, err
}

// Queue the whole set while the server answers the time and owner requests.
func (d *display) internProperties() error {
	pending := make(map[x.Atom]x.InternAtomCookie)
	for _, name := range []string{"TARGETS", gnome, uriList, utf8String, plainUTF8, secret} {
		target := d.atoms[name]
		prop := "_SCLIP_" + strconv.Itoa(int(target)) + "_" + strconv.Itoa(d.aborted)
		pending[target] = x.InternAtom(d.Conn, false, uint16(len(prop)), prop)
	}
	props := make(map[x.Atom]x.Atom)
	for target, cookie := range pending {
		reply, err := cookie.Reply()
		if err != nil {
			return err
		}
		props[target] = reply.Atom
	}
	d.props = props
	return nil
}

// A late reply must not write to a property reused by the next read.
func (d *display) abandon() {
	d.aborted++
	d.props = nil
}

func (r *selectionRead) read(ctx context.Context) (Content, error) {
	list := r.request(r.atoms["TARGETS"])
	if err := r.convert(ctx, list, nil); err != nil {
		return Content{}, err
	}
	targets := make(map[x.Atom]bool)
	for raw := list.data; len(raw) >= 4; raw = raw[4:] {
		targets[x.Atom(xgb.Get32(raw))] = true
	}
	for _, name := range []string{gnome, uriList, utf8String, plainUTF8} {
		if !targets[r.atoms[name]] {
			continue
		}
		content := r.request(r.atoms[name])
		var hint *conversion
		if targets[r.atoms[secret]] {
			hint = r.request(r.atoms[secret])
		}
		if err := r.convert(ctx, content, hint); err != nil {
			return Content{}, err
		}
		item := decode(name, strings.ReplaceAll(string(content.data), "\r\n", "\n"))
		if hint == nil {
			return item, nil
		}
		if item.Kind == None {
			if !hint.done {
				r.abandon()
			}
			return item, nil
		}
		if err := r.convert(ctx, hint, nil); err != nil {
			return Content{}, err
		}
		item.Secret = string(hint.data) == "secret"
		return item, nil
	}
	return Content{}, nil
}

func decode(name, text string) Content {
	if text == "" {
		return Content{}
	}
	if name == utf8String || name == plainUTF8 {
		return Content{Kind: Text, Text: text}
	}
	item := Content{Kind: Files}
	if name == gnome {
		var action string
		action, text, _ = strings.Cut(text, "\n")
		item.Cut = action == "cut"
	}
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.HasPrefix(line, "file://") {
			continue
		}
		u, err := url.Parse(line)
		if err == nil && u.User == nil && (u.Host == "" || strings.EqualFold(u.Host, "localhost")) &&
			strings.HasPrefix(u.Path, "/") && !strings.ContainsRune(u.Path, 0) {
			item.Paths = append(item.Paths, u.Path)
		}
	}
	if len(item.Paths) == 0 {
		return Content{}
	}
	return item
}

type conversion struct {
	target x.Atom
	incr   bool
	done   bool
	data   []byte
	err    error
}

func (r *selectionRead) request(target x.Atom) *conversion {
	x.ConvertSelection(r.Conn, r.window, r.atoms["CLIPBOARD"], target, r.props[target], r.when)
	return &conversion{target: target}
}

func (r *selectionRead) matches(c *conversion, event xgb.Event) bool {
	prop := r.props[c.target]
	switch e := event.(type) {
	case x.SelectionNotifyEvent:
		if c.incr || e.Requestor != r.window || e.Selection != r.atoms["CLIPBOARD"] || e.Target != c.target {
			return false
		}
		if e.Property == 0 {
			c.err = errors.New("X11 selection conversion refused")
			return true
		}
		return e.Property == prop
	case x.PropertyNotifyEvent:
		return c.incr && e.Window == r.window && e.Atom == prop && e.State == x.PropertyNewValue
	}
	return false
}

// A password hint may arrive first, including as a sequence of INCR chunks.
func (r *selectionRead) convert(ctx context.Context, main, hint *conversion) error {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for !main.done {
		var ready *conversion
		err := r.wait(ctx, timer.C, func(event xgb.Event) bool {
			if _, ok := event.(xfixes.SelectionNotifyEvent); ok {
				return true
			}
			if r.matches(main, event) {
				ready = main
			} else if hint != nil && !hint.done && r.matches(hint, event) {
				ready = hint
			}
			return ready != nil
		})
		if err != nil {
			return err
		}
		if ready == nil {
			return ownerChanged
		}
		if ready.err == nil {
			ready.err = r.receive(ready, ready == main && (hint == nil || hint.done))
		}
		if ready.err != nil {
			ready.done = true
		}
		if ready == main && !main.done {
			timer.Reset(5 * time.Second)
		}
	}
	return main.err
}

func (r *selectionRead) receive(c *conversion, last bool) error {
	// Deleting each property acknowledges the chunk to the owner.
	get := x.GetProperty(r.Conn, true, r.window, r.props[c.target], x.GetPropertyTypeAny, 0, 0x1fffffff)
	if last && c.target != r.atoms["TARGETS"] && !c.incr {
		r.last = x.GetSelectionOwner(r.Conn, r.atoms["CLIPBOARD"])
	}
	p, err := get.Reply()
	if err != nil {
		return err
	}
	switch {
	case !c.incr && p.Type == r.atoms["INCR"]:
		c.incr = true
		r.last = x.GetSelectionOwnerCookie{}
	case !c.incr:
		c.data, c.done = p.Value, true
	case len(p.Value) == 0:
		c.done = true
	default:
		c.data = append(c.data, p.Value...)
	}
	return nil
}
