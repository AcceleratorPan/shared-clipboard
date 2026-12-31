package clipboard

import (
	"context"
	"crypto/sha256"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jezek/xgb"
	x "github.com/jezek/xgb/xproto"
)

func TestMain(m *testing.M) {
	// Xvfb resets when the last client exits, racing the next test's connection.
	if os.Getenv("DISPLAY") != "" {
		conn, err := xgb.NewConn()
		if err != nil {
			panic(err)
		}
		defer conn.Close()
	}
	m.Run()
}

func openClipboard(t *testing.T) Clipboard {
	t.Helper()
	if os.Getenv("DISPLAY") == "" {
		t.Skip("requires DISPLAY")
	}
	c, err := New()
	check(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func copyWithXclip(t *testing.T, c Clipboard, target, text string) {
	t.Helper()
	// xclip forks before its child has flushed the ownership request.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	changed, err := c.Watch(ctx)
	check(t, err)
	cmd := exec.Command("xclip", "-selection", "clipboard", "-in", "-target", target)
	cmd.Stdin = strings.NewReader(text)
	check(t, cmd.Run())
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("xclip did not take ownership")
	}
}

func pasteWithXclip(t *testing.T, target string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-out", "-target", target).Output()
	check(t, err)
	return string(out)
}

type peer struct {
	*xgb.Conn
	window x.Window
	atoms  map[string]x.Atom
}

func newPeer(t *testing.T, names ...string) *peer {
	t.Helper()
	conn, err := xgb.NewConn()
	check(t, err)
	t.Cleanup(conn.Close)
	w, err := x.NewWindowId(conn)
	check(t, err)
	root := x.Setup(conn).DefaultScreen(conn).Root
	check(t, x.CreateWindowChecked(conn, 0, w, root, 0, 0, 1, 1, 0, x.WindowClassInputOutput, 0, 0, nil).Check())
	p := &peer{conn, w, make(map[string]x.Atom)}
	for _, name := range append(names, "CLIPBOARD", "TARGETS") {
		a, err := x.InternAtom(conn, false, uint16(len(name)), name).Reply()
		check(t, err)
		p.atoms[name] = a.Atom
	}
	return p
}

func (p *peer) own(t *testing.T, values map[string]string) {
	t.Helper()
	check(t, x.SetSelectionOwnerChecked(p.Conn, p.window, p.atoms["CLIPBOARD"], x.TimeCurrentTime).Check())
	if values == nil {
		return
	}
	data := make(map[x.Atom][]byte)
	targets := make([]byte, 4*len(values))
	for name, value := range values {
		atom := p.atoms[name]
		xgb.Put32(targets[4*len(data):], uint32(atom))
		data[atom] = []byte(value)
	}
	go func() {
		for {
			event, _ := p.WaitForEvent()
			if event == nil {
				return
			}
			e, ok := event.(x.SelectionRequestEvent)
			if !ok {
				continue
			}
			reply := x.SelectionNotifyEvent{Time: e.Time, Requestor: e.Requestor, Selection: e.Selection, Target: e.Target}
			if e.Target == p.atoms["TARGETS"] {
				x.ChangeProperty(p.Conn, 0, e.Requestor, e.Property, x.AtomAtom, 32, uint32(len(values)), targets)
				reply.Property = e.Property
			} else if value, ok := data[e.Target]; ok {
				x.ChangeProperty(p.Conn, 0, e.Requestor, e.Property, e.Target, 8, uint32(len(value)), value)
				reply.Property = e.Property
			}
			x.SendEvent(p.Conn, false, e.Requestor, 0, string(reply.Bytes()))
		}
	}()
}

func TestText(t *testing.T) {
	c := openClipboard(t)
	const text = "Hello, Καλημέρα\n世界 🌍\nمرحبا\n"
	copyWithXclip(t, c, "UTF8_STRING", strings.ReplaceAll(text, "\n", "\r\n"))
	got, err := c.Read(t.Context())
	check(t, err)
	if got.Kind != Text || got.Text != text {
		t.Fatalf("read %+v", got)
	}
	check(t, c.WriteText(text))
	if out := pasteWithXclip(t, "UTF8_STRING"); out != text {
		t.Fatalf("pasted %q", out)
	}
}

func TestFiles(t *testing.T) {
	c := openClipboard(t)
	paths := []string{"/tmp/a b%#", "/tmp/猫"}
	const a, b = "file:///tmp/a%20b%25%23", "file:///tmp/%E7%8C%AB"
	values := map[string]string{
		"x-special/gnome-copied-files":   "copy\n" + a + "\n" + b,
		"text/uri-list":                  a + "\r\n" + b + "\r\n",
		"application/x-kde-cutselection": "0",
	}
	check(t, c.WriteFiles(paths))
	for target, want := range values {
		if out := pasteWithXclip(t, target); out != want {
			t.Fatalf("%s = %q, want %q", target, out, want)
		}
	}
	read := func() {
		t.Helper()
		got, err := c.Read(t.Context())
		check(t, err)
		if got.Kind != Files || got.Cut || !slices.Equal(got.Paths, paths) {
			t.Fatalf("read %+v", got)
		}
	}
	p := newPeer(t, "x-special/gnome-copied-files", "text/uri-list", "application/x-kde-cutselection", "UTF8_STRING")
	values["UTF8_STRING"] = "other text"
	p.own(t, values)
	read()
	copyWithXclip(t, c, "text/uri-list", a+"\r\nfile://localhost/tmp/%E7%8C%AB\r\n")
	read()
}

func TestCutAndSecret(t *testing.T) {
	c := openClipboard(t)
	copyWithXclip(t, c, "x-special/gnome-copied-files", "cut\nfile:///tmp/a")
	got, err := c.Read(t.Context())
	check(t, err)
	if got.Kind != Files || !got.Cut {
		t.Fatalf("cut file: %+v", got)
	}
	p := newPeer(t, "UTF8_STRING", "x-kde-passwordManagerHint")
	p.own(t, map[string]string{"UTF8_STRING": "hidden", "x-kde-passwordManagerHint": "secret"})
	got, err = c.Read(t.Context())
	check(t, err)
	if got.Kind != Text || !got.Secret {
		t.Fatal("missing secret flag")
	}
}

func TestLargeText(t *testing.T) {
	c := openClipboard(t)
	text := strings.Repeat("abc🌍\n", 500_000)
	want := sha256.Sum256([]byte(text))
	copyWithXclip(t, c, "UTF8_STRING", text)
	got, err := c.Read(t.Context())
	check(t, err)
	if got.Kind != Text || sha256.Sum256([]byte(got.Text)) != want {
		t.Fatal("4 MB read mismatch")
	}
	check(t, c.WriteText(text))
	if sha256.Sum256([]byte(pasteWithXclip(t, "UTF8_STRING"))) != want {
		t.Fatal("4 MB paste mismatch")
	}
}

func TestSilentOwner(t *testing.T) {
	c := openClipboard(t)
	newPeer(t).own(t, nil)
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	_, err := c.Read(ctx)
	if err == nil || ctx.Err() != nil || time.Since(start) < 5*time.Second {
		t.Fatalf("Read returned %v after %v", err, time.Since(start))
	}
	copyWithXclip(t, c, "UTF8_STRING", "recovered")
	got, err := c.Read(t.Context())
	check(t, err)
	if got.Text != "recovered" {
		t.Fatalf("after timeout: %+v", got)
	}
}

func (p *peer) pasteText(t *testing.T) *x.GetPropertyReply {
	t.Helper()
	prop := p.atoms["DEST"]
	x.ConvertSelection(p.Conn, p.window, p.atoms["CLIPBOARD"], p.atoms["UTF8_STRING"], prop, x.TimeCurrentTime)
	event, xerr := p.WaitForEvent()
	check(t, xerr)
	if notify, ok := event.(x.SelectionNotifyEvent); !ok || notify.Property != prop {
		t.Fatalf("selection response: %v", event)
	}
	reply, err := x.GetProperty(p.Conn, true, p.window, prop, 0, 0, 65535).Reply()
	check(t, err)
	return reply
}

func TestDirectPaste(t *testing.T) {
	c := openClipboard(t)
	p := newPeer(t, "UTF8_STRING", "DEST")
	for _, size := range []int{100_000, 200_000} {
		text := strings.Repeat("x", size)
		check(t, c.WriteText(text))
		got := p.pasteText(t)
		if got.Type != p.atoms["UTF8_STRING"] || string(got.Value) != text {
			t.Fatalf("expected %d bytes in a single UTF8_STRING property", size)
		}
	}
}

func TestRequestorDestroyed(t *testing.T) {
	c := openClipboard(t)
	text := strings.Repeat("x", 300_000)
	check(t, c.WriteText(text))
	p := newPeer(t, "UTF8_STRING", "INCR", "DEST")
	if p.pasteText(t).Type != p.atoms["INCR"] {
		t.Fatal("expected INCR")
	}
	check(t, x.DestroyWindowChecked(p.Conn, p.window).Check())
	if pasteWithXclip(t, "UTF8_STRING") != text {
		t.Fatal("paste failed after requestor was destroyed")
	}
}

func TestWatch(t *testing.T) {
	c := openClipboard(t)
	changes, err := c.Watch(t.Context())
	check(t, err)
	check(t, c.WriteText("own"))
	select {
	case <-changes:
		t.Fatal("own write signalled")
	case <-time.After(100 * time.Millisecond):
	}
	wait := func() {
		t.Helper()
		select {
		case <-changes:
		case <-time.After(2 * time.Second):
			t.Fatal("missing change signal")
		}
	}
	copyWithXclip(t, c, "UTF8_STRING", "external")
	wait()
	other := openClipboard(t)
	check(t, other.WriteText("second"))
	wait()
}

func TestImageOnly(t *testing.T) {
	c := openClipboard(t)
	copyWithXclip(t, c, "image/png", "png")
	got, err := c.Read(t.Context())
	check(t, err)
	if got.Kind != None {
		t.Fatalf("image returned kind %v", got.Kind)
	}
}
