package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"sclip/internal/bundle"
	"sclip/internal/client"
	"sclip/internal/clipboard"
	"sclip/internal/proto"
)

type fakeClipboard struct {
	clipboard.Content
	changes chan struct{}
	writes  int
	readErr func() error
}

func (c *fakeClipboard) Watch(context.Context) (<-chan struct{}, error) { return c.changes, nil }
func (c *fakeClipboard) Close() error                                   { return nil }

func (c *fakeClipboard) Read(context.Context) (clipboard.Content, error) {
	if c.readErr != nil {
		return clipboard.Content{}, c.readErr()
	}
	return c.Content, nil
}

func (c *fakeClipboard) WriteText(s string) error {
	c.Content = text(s)
	c.writes++
	return nil
}

func (c *fakeClipboard) WriteFiles(paths []string) error {
	c.Content = files(paths...)
	c.writes++
	return nil
}

type popup struct{ title, body string }
type fakeNotifier struct{ shown []popup }

func (n *fakeNotifier) Show(title, body string) { n.shown = append(n.shown, popup{title, body}) }
func (n *fakeNotifier) Close() error            { return nil }

type fakeServer struct {
	conn    *fakeConn
	offline atomic.Bool
	stuck   atomic.Bool
	stolen  atomic.Bool
	dials   atomic.Int32
	state   proto.State
	order   int64
	puts    []client.Frame
	gets    []int64
	times   []time.Time
	data    map[int64][]byte
	manual  bool
	errors  []proto.Error
	pings   int
	hold    chan struct{}
	stream  io.ReadCloser
	cuts    int
}

type fakeConn struct {
	*fakeServer
	in     chan client.Frame
	closed chan struct{}
}

func (s *fakeServer) Connect(ctx context.Context, _ int64, _ bool) (client.Connection, error) {
	s.dials.Add(1)
	if s.stuck.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.offline.Load() {
		return nil, errors.New("offline")
	}
	c := &fakeConn{s, make(chan client.Frame, 16), make(chan struct{})}
	s.conn = c
	state := s.state
	c.in <- client.Frame{Message: proto.Message{Type: proto.TypeState, State: &state}}
	if s.stolen.Load() {
		c.Close()
	}
	return c, nil
}

func (c *fakeConn) Next() (proto.Message, []byte, time.Time, error) {
	select {
	case f := <-c.in:
		return f.Message, f.Data, time.Now(), nil
	case <-c.closed:
		return proto.Message{}, nil, time.Time{}, io.EOF
	}
}

func (c *fakeConn) Heard() time.Time { return time.Time{} }

func (c *fakeConn) Close() error {
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}

func (c *fakeConn) Write(frames ...client.Frame) error {
	for _, f := range frames {
		switch f.Type {
		case proto.TypePut:
			f.Age = f.CopyAge()
			c.puts = append(c.puts, f)
			if c.manual {
				continue
			}
			m := proto.Message{Type: proto.TypeDone, ID: f.ID}
			if len(c.errors) > 0 {
				m.Error, c.errors = &c.errors[0], c.errors[1:]
			} else {
				c.order++
				m.Order = c.order
			}
			c.in <- client.Frame{Message: m}
		case proto.TypeGet:
			item := c.state.Text
			if f.Channel == proto.Files {
				item = c.state.Files
			}
			c.gets = append(c.gets, item.Order)
			data := c.data[item.Order]
			if item.Size > proto.MaxInline {
				data = nil
			}
			c.in <- client.Frame{Message: proto.Message{Type: proto.TypeItem, ID: f.ID, Item: item}, Data: data}
		case proto.TypePing:
			c.pings++
		}
	}
	return nil
}

func (s *fakeServer) PutFiles(ctx context.Context, m proto.Message, age func() int64, write func(io.Writer) error) (int64, error) {
	m.Age = age()
	var data bytes.Buffer
	if err := write(&data); err != nil {
		return 0, err
	}
	s.puts = append(s.puts, client.Frame{Message: m, Data: data.Bytes()})
	s.order++
	order := s.order
	if s.hold != nil {
		select {
		case <-s.hold:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return order, nil
}

func (s *fakeServer) GetFiles(_ context.Context, n int64) (io.ReadCloser, error) {
	s.gets = append(s.gets, n)
	s.times = append(s.times, time.Now())
	if s.stream != nil {
		body := s.stream
		s.stream = nil
		return body, nil
	}
	if s.cuts > 0 {
		s.cuts--
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	return io.NopCloser(bytes.NewReader(s.data[n])), nil
}

type fixture struct {
	*testing.T
	cb      fakeClipboard
	pop     fakeNotifier
	s       fakeServer
	a       *agent
	cmd     chan command
	cancel  context.CancelFunc
	cache   string
	network chan struct{}
	sleep   atomic.Int64
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func test(t *testing.T, run func(*fixture)) {
	synctest.Test(t, func(t *testing.T) {
		f := &fixture{T: t, cache: t.TempDir(), cmd: make(chan command), network: make(chan struct{}, 1)}
		f.cb.changes = make(chan struct{}, 1)
		f.s.data = make(map[int64][]byte)
		for _, dir := range []string{"incoming", "outgoing"} {
			must(t, os.Mkdir(filepath.Join(f.cache, dir), 0700))
		}
		f.start()
		defer func() { f.cancel() }()
		run(f)
	})
}

func (f *fixture) start() {
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	start := time.Now()
	slept := func() time.Duration { return time.Duration(f.sleep.Load()) }
	f.a = &agent{
		cb: &f.cb, pop: &f.pop, server: &f.s, cfg: client.Config{DeviceID: "A"},
		cache: f.cache, statePath: filepath.Join(f.cache, "state.json"),
		network: f.network, slept: slept, now: func() time.Duration { return time.Since(start) + slept() },
	}
	if err := loadJSON(f.a.statePath, &f.a.state); !errors.Is(err, os.ErrNotExist) {
		must(f.T, err)
	}
	go func() {
		if err := f.a.run(ctx, f.cmd); err != nil {
			f.Error(err)
		}
	}()
	time.Sleep(10 * time.Second) // The agent hesitates to replace a younger connection.
	synctest.Wait()
}

func (f *fixture) event(s proto.State, payload ...proto.Channel) {
	f.s.state = s
	frame := client.Frame{Message: proto.Message{Type: proto.TypeState, State: &s}}
	if len(payload) != 0 {
		frame.Channel = payload[0]
		item := s.Text
		if frame.Channel == proto.Files {
			item = s.Files
		}
		frame.Data = f.s.data[item.Order]
	}
	f.s.conn.in <- frame
	synctest.Wait()
}

func (f *fixture) done(i int, n int64, err *proto.Error) {
	f.s.conn.in <- client.Frame{Message: proto.Message{Type: proto.TypeDone, ID: f.s.puts[i].ID, Order: n, Error: err}}
	synctest.Wait()
}

func (f *fixture) remote(n int64, content string) {
	f.s.order = max(f.s.order, n)
	f.s.data[n] = bundle.EncodeText(content)
	f.event(proto.State{Text: &proto.Item{Order: n, DeviceID: "B"}}, proto.Text)
}

func (f *fixture) remoteFiles(n, raw int64) *proto.Item {
	tree, err := bundle.Scan(f.Context(), []string{f.file("photos", 3)}, 0)
	must(f.T, err)
	var b bytes.Buffer
	must(f.T, tree.Pack(f.Context(), &b))
	f.s.data[n] = b.Bytes()
	f.s.order = n
	return &proto.Item{Order: n, DeviceID: "B", Size: int64(b.Len()), FilesMeta: &proto.FilesMeta{Names: []string{"photos"}, Count: 1, RawSize: raw}}
}

func (f *fixture) command(action string) {
	f.Helper()
	r := make(reply, 1)
	f.cmd <- command{action, r}
	if res := <-r; res.Error != "" {
		f.Fatal(res.Error)
	}
	synctest.Wait()
}

func text(s string) clipboard.Content { return clipboard.Content{Kind: clipboard.Text, Text: s} }
func files(p ...string) clipboard.Content {
	return clipboard.Content{Kind: clipboard.Files, Paths: p}
}

func (f *fixture) copy(c clipboard.Content) {
	f.cb.Content = c
	f.cb.changes <- struct{}{}
	synctest.Wait()
}

func (f *fixture) file(name string, size int64) string {
	p := filepath.Join(f.cache, name)
	must(f.T, os.WriteFile(p, nil, 0644))
	must(f.T, os.Truncate(p, size))
	return p
}

func (f *fixture) popup(title, body string) {
	f.Helper()
	if len(f.pop.shown) == 0 || f.pop.shown[len(f.pop.shown)-1] != (popup{title, body}) {
		f.Fatal(f.pop.shown)
	}
}

func (f *fixture) uploaded(i int) string {
	f.Helper()
	s, err := bundle.DecodeText(f.s.puts[i].Data, proto.MaxText)
	must(f.T, err)
	return s
}

func TestUploads(t *testing.T) {
	test(t, func(f *fixture) {
		const title = "Copied to shared clipboard"
		x := strings.Repeat("界", 1233) + "🙂"
		f.copy(text(x))
		f.popup(title, "Text, 1,234 characters")
		if f.uploaded(0) != x {
			f.Fatal("text differs")
		}
		a := f.file("report.pdf", 2100000)
		f.copy(files(a))
		f.popup(title, "report.pdf, 2.1 MB")
		b, c := f.file("b", 1), f.file("c", 1)
		f.copy(files(a, b, c))
		f.popup(title, "report.pdf and 2 more, 2.1 MB")
		link := filepath.Join(f.cache, "link")
		must(f.T, os.Symlink(a, link))
		f.copy(files(b, link))
		f.popup(title, "b, 1 byte. 1 link or special file was skipped.")
		for i, count := range []int{1, 3, 1} {
			p := f.s.puts[i+1]
			if p.Channel != proto.Files || p.Meta.Count != count || len(p.Data) == 0 {
				f.Fatal("wrong files upload", i)
			}
		}
	})
}

func TestClipboardManager(t *testing.T) {
	test(t, func(f *fixture) {
		f.remote(1, "a\nb")
		if f.cb.Text != "a\nb" {
			f.Fatal(f.cb.Text)
		}
		f.copy(text("a\r\nb"))
		f.event(proto.State{Files: f.remoteFiles(2, 3)}, proto.Files)
		f.copy(files(f.cb.Paths...))
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(f.cb.Paths[0])}
		f.copy(text(u.String()))
		if len(f.s.puts) != 0 {
			f.Fatal("echo")
		}
	})
}

func TestRecopy(t *testing.T) {
	test(t, func(f *fixture) {
		f.copy(text("x"))
		f.remote(2, "y")
		f.copy(text("x"))
		if len(f.s.puts) != 2 || f.uploaded(1) != "x" {
			f.Fatal("missing second copy")
		}
	})
}

func TestUnshared(t *testing.T) {
	test(t, func(f *fixture) {
		f.command("pause")
		f.copy(text("paused"))
		f.command("resume")
		f.copy(text("paused"))
		f.copy(files(f.file("big", proto.AutoLimit+1)))
		if len(f.s.puts) != 1 || f.uploaded(0) != "paused" {
			f.Fatal("unexpected automatic uploads")
		}
		f.popup("Not shared", aboveLimit)
		f.command("pause")
		f.command("send")
		if len(f.s.puts) != 2 || f.s.puts[1].Meta.RawSize != proto.AutoLimit+1 {
			f.Fatal("manual send")
		}
	})
}

func TestSlowFolder(t *testing.T) {
	test(t, func(f *fixture) {
		f.s.hold = make(chan struct{})
		dir := f.TempDir()
		must(f.T, os.WriteFile(filepath.Join(dir, "big"), make([]byte, proto.SmallFiles+1), 0600))
		f.copy(files(dir))
		f.copy(text("later"))
		f.popup("Copied to shared clipboard", "Text, 5 characters")
		close(f.s.hold)
		synctest.Wait()
		f.copy(text("later"))
		if len(f.s.puts) != 2 || f.s.puts[0].Seq >= f.s.puts[1].Seq || f.s.puts[1].Channel != proto.Text {
			f.Fatal("folder overtook the text")
		}
	})
}

func TestFilesRemoved(t *testing.T) {
	test(t, func(f *fixture) {
		old := &proto.Item{Order: 1, DeviceID: "B"}
		f.event(proto.State{Text: old, Files: f.remoteFiles(2, 3)}, proto.Files)
		f.event(proto.State{Text: old})
		if f.cb.Kind != clipboard.Files || len(f.s.gets) != 0 {
			f.Fatal(f.s.gets)
		}
	})
}

func TestRetry(t *testing.T) {
	test(t, func(f *fixture) {
		fail := proto.Error{Status: 503, Error: "Unavailable."}
		f.s.errors = []proto.Error{fail}
		f.copy(text("x"))
		if len(f.s.puts) != 2 || f.s.puts[0].ID != f.s.puts[1].ID {
			f.Fatal("retry changed id")
		}
		f.popup("Copied to shared clipboard", "Text, 1 character")
		f.s.errors = []proto.Error{fail, fail, fail}
		f.copy(text("y"))
		if len(f.s.puts) != 5 || len(f.pop.shown) != 2 {
			f.Fatal(f.pop.shown)
		}
		f.popup("Not shared", "Unavailable.")
	})
}

func TestConflict(t *testing.T) {
	test(t, func(f *fixture) {
		f.s.errors = []proto.Error{
			{Status: 409, DeviceID: "B", DeviceName: "Desk"},
			{Status: 409, DeviceID: "A"},
		}
		f.copy(text("x"))
		f.popup("Not shared", "A newer copy from Desk took its place.")
		f.copy(text("y"))
		if len(f.pop.shown) != 1 || len(f.s.puts) != 2 {
			f.Fatal(f.pop.shown)
		}
	})
}

func TestRestartAndReconnect(t *testing.T) {
	test(t, func(f *fixture) {
		f.remote(1, "old")
		f.cancel()
		synctest.Wait()
		f.cb.Content = text("existing")
		f.start()
		f.s.conn.Close()
		synctest.Wait()
		if f.cb.Text != "existing" || len(f.s.puts) != 0 || f.s.dials.Load() != 3 {
			f.Fatal("clipboard changed across restart or reconnect")
		}
	})
}

func TestIgnoreSecretAndCut(t *testing.T) {
	test(t, func(f *fixture) {
		f.copy(clipboard.Content{Kind: clipboard.Text, Text: "x", Secret: true})
		f.copy(clipboard.Content{Kind: clipboard.Files, Paths: []string{f.file("cut", 1)}, Cut: true})
		if len(f.s.puts) != 0 || len(f.pop.shown) != 0 {
			f.Fatal(f.pop.shown)
		}
	})
}

func TestManualGet(t *testing.T) {
	test(t, func(f *fixture) {
		item := f.remoteFiles(1, 84000000)
		item.Size = proto.MaxInline + 1
		f.event(proto.State{Files: item})
		f.popup("Files ready on shared clipboard", "photos, 84 MB. Run sclip get files.")
		if len(f.s.gets) != 0 {
			f.Fatal(f.s.gets)
		}
		f.command("pause")
		f.command("get files")
		if f.cb.Kind != clipboard.Files || !slices.Equal(f.s.gets, []int64{1, 1}) {
			f.Fatal(f.s.gets)
		}
	})
}

func TestCleanup(t *testing.T) {
	test(t, func(f *fixture) {
		dir := f.a.incoming()
		for _, name := range []string{"old", "latest", "recent"} {
			p := filepath.Join(dir, name)
			must(f.T, os.Mkdir(p, 0700))
			must(f.T, os.Chtimes(p, time.Now(), time.Now()))
			time.Sleep(time.Minute)
			if name == "old" {
				time.Sleep(10 * time.Minute)
			}
		}
		must(f.T, os.Mkdir(filepath.Join(dir, "partial"), 0700))
		f.file("incoming/partial.part", 0)
		temp := f.file("outgoing/leftover", 1)
		startup(f.cache)
		entries, err := os.ReadDir(dir)
		must(f.T, err)
		if len(entries) != 2 || entries[0].Name() != "latest" || entries[1].Name() != "recent" {
			f.Fatal(entries)
		}
		if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
			f.Fatal("outgoing file survived")
		}
		time.Sleep(10 * time.Minute)
		cleanup(dir)
		entries, err = os.ReadDir(dir)
		must(f.T, err)
		if len(entries) != 1 || entries[0].Name() != "recent" {
			f.Fatal(entries)
		}
	})
}

func TestRecopyAfterExpiryAndPause(t *testing.T) {
	test(t, func(f *fixture) {
		f.copy(text("x"))
		f.event(proto.State{Text: &proto.Item{Order: 1, DeviceID: "A"}})
		f.event(proto.State{})
		f.copy(text("x"))
		if len(f.s.puts) != 2 {
			f.Fatal("copy after expiry was ignored")
		}
		f.command("pause")
		f.remote(3, "y")
		f.command("resume")
		f.copy(text("x"))
		if len(f.s.puts) != 3 || f.uploaded(2) != "x" {
			f.Fatal("copy after resume was ignored")
		}
	})
}

func TestRecopyExpiredTextAfterGet(t *testing.T) {
	test(t, func(f *fixture) {
		f.s.data[1] = bundle.EncodeText("x")
		newer := f.remoteFiles(2, 3)
		f.event(proto.State{Text: &proto.Item{Order: 1, DeviceID: "B"}, Files: newer}, proto.Files)
		f.command("get text")
		if f.cb.Text != "x" {
			f.Fatal("get did not restore the older text")
		}
		f.event(proto.State{Files: newer})
		f.copy(text("x"))
		if len(f.s.puts) != 1 || f.uploaded(0) != "x" {
			f.Fatal("expired text ignored")
		}
	})
}

func TestRecopyAfterNewerFilesAnnouncement(t *testing.T) {
	test(t, func(f *fixture) {
		f.s.manual = true
		f.copy(text("x"))
		f.event(proto.State{Text: &proto.Item{Order: 1, DeviceID: "A"}, Files: f.remoteFiles(2, 84000000)})
		f.done(0, 1, nil)
		f.popup("Files ready on shared clipboard", "photos, 84 MB. Run sclip get files.")
		f.copy(text("x"))
		if len(f.s.puts) != 2 || f.s.puts[0].Seq >= f.s.puts[1].Seq || f.uploaded(1) != "x" {
			f.Fatal("new copy ignored")
		}
	})
}

func TestSecondSignalDuringRead(t *testing.T) {
	test(t, func(f *fixture) {
		f.cb.readErr = func() error {
			f.cb.readErr = nil
			f.cb.changes <- struct{}{}
			return errors.New("owner changed")
		}
		f.copy(text("x"))
		if len(f.s.puts) != 1 || len(f.pop.shown) != 1 {
			f.Fatal(f.pop.shown)
		}
		f.popup("Copied to shared clipboard", "Text, 1 character")
	})
}

func TestReadFailure(t *testing.T) {
	test(t, func(f *fixture) {
		f.cb.readErr = func() error { return errors.New("no reply") }
		f.command("pause")
		f.copy(text("x"))
		if len(f.pop.shown) != 0 {
			f.Fatal(f.pop.shown)
		}
		f.command("resume")
		f.copy(text("y"))
		f.popup("Not shared", "Could not read the clipboard.")
	})
}

func TestOnlyLinks(t *testing.T) {
	test(t, func(f *fixture) {
		f.s.manual = true
		f.copy(files(f.file("a", 3)))
		link := filepath.Join(f.cache, "link")
		must(f.T, os.Symlink("a", link))
		f.copy(files(link))
		f.popup("Not shared", "There are no regular files or folders to share.")
		f.done(0, 1, nil)
		f.popup("Copied to shared clipboard", "a, 3 bytes")
		if len(f.s.puts) != 1 {
			f.Fatal("unexpected upload")
		}
	})
}

func TestImmediatePutAndPopup(t *testing.T) {
	test(t, func(f *fixture) {
		f.s.manual = true
		start := time.Now()
		f.copy(text("x"))
		if len(f.s.puts) != 1 || time.Since(start) != 0 || f.s.puts[0].Age != 0 || len(f.pop.shown) != 0 {
			f.Fatal("put was delayed or announced early")
		}
		f.done(0, 1, nil)
		f.popup("Copied to shared clipboard", "Text, 1 character")
		if time.Since(start) != 0 {
			f.Fatal("popup was delayed")
		}
	})
}

func TestResendBothChannels(t *testing.T) {
	test(t, func(f *fixture) {
		f.s.manual = true
		f.copy(text("first"))
		f.copy(files(f.file("small", 12)))
		time.Sleep(time.Second)
		f.s.conn.Close()
		synctest.Wait()
		if len(f.s.puts) != 4 {
			f.Fatal("missing retries")
		}
		for _, p := range f.s.puts[:2] {
			if !slices.ContainsFunc(f.s.puts[2:], func(q client.Frame) bool {
				return q.ID == p.ID && q.Seq == p.Seq && q.Age > p.Age
			}) {
				f.Fatal("wrong retry", p.Channel)
			}
		}
		f.copy(text("replacement"))
		f.done(0, 1, nil)
		if len(f.pop.shown) != 0 || f.a.Handled != 0 {
			f.Fatal("accepted late answer")
		}
	})
}

func (f *fixture) disconnect() {
	f.s.offline.Store(true)
	f.s.conn.Close()
	synctest.Wait()
}

func TestOfflineCopy(t *testing.T) {
	test(t, func(f *fixture) {
		f.disconnect()
		f.copy(text("soon"))
		f.s.offline.Store(false)
		time.Sleep(time.Second)
		synctest.Wait()
		if len(f.s.puts) != 1 || f.uploaded(0) != "soon" {
			f.Fatal("missing queued copy")
		}
		f.disconnect()
		for _, s := range []string{"missed", "again"} {
			f.copy(text(s))
			time.Sleep(5 * time.Second)
			synctest.Wait()
			f.popup("Not shared", disconnected)
		}
		if len(f.pop.shown) != 2 {
			f.Fatal(f.pop.shown)
		}
		f.s.state = proto.State{Text: &proto.Item{Order: 2, DeviceID: "B"}}
		f.s.offline.Store(false)
		f.network <- struct{}{}
		synctest.Wait()
		if f.cb.Text != "again" || f.a.Handled != 2 || len(f.s.puts) != 1 {
			f.Fatal("lost offline clipboard")
		}
		f.copy(text("again"))
		if len(f.s.puts) != 2 {
			f.Fatal("recopy ignored")
		}
	})
}

func TestRemoteDuringUpload(t *testing.T) {
	for _, tc := range []struct {
		name    string
		order   int64
		failure *proto.Error
		want    string
	}{
		{"newer", 1, nil, "remote"},
		{"older", 3, nil, "local"},
		{"failed", 0, &proto.Error{Status: 400, Error: "Rejected."}, "remote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			test(t, func(f *fixture) {
				f.s.manual = true
				f.copy(text("local"))
				if tc.failure == nil {
					f.remote(2, "remote")
				} else {
					f.s.data[2] = bundle.EncodeText("remote")
					f.event(proto.State{Text: &proto.Item{Order: 2, DeviceID: "B"}})
				}
				if f.cb.Text != "local" {
					f.Fatal("applied before done")
				}
				f.done(0, tc.order, tc.failure)
				if f.cb.Text != tc.want || (len(f.s.gets) != 0) != (tc.failure != nil) {
					f.Fatal(f.cb.Text, f.s.gets)
				}
			})
		})
	}
}

func TestIncoming(t *testing.T) {
	test(t, func(f *fixture) {
		item := f.remoteFiles(1, proto.SmallFiles+1)
		item.Size = 0
		r, w := io.Pipe()
		f.s.stream = r
		f.s.cuts = 2
		f.event(proto.State{Incoming: item})
		_, err := w.Write(f.s.data[1])
		must(f.T, err)
		synctest.Wait()
		dir := f.a.incoming()
		entries, err := os.ReadDir(dir)
		must(f.T, err)
		if len(entries) != 2 || !entries[0].IsDir() || entries[1].Name() != entries[0].Name()+".part" {
			f.Fatal("not staging during upload")
		}
		if _, err := os.Stat(filepath.Join(dir, entries[0].Name(), "photos")); err != nil || f.cb.writes != 0 {
			f.Fatal("not unpacked before commit or applied too soon")
		}
		must(f.T, w.CloseWithError(io.ErrUnexpectedEOF))
		synctest.Wait()
		entries, err = os.ReadDir(dir)
		must(f.T, err)
		if len(entries) != 0 {
			f.Fatal("failed upload retained")
		}
		time.Sleep(3500 * time.Millisecond)
		synctest.Wait()
		if f.cb.Kind != clipboard.Files || f.cb.writes != 1 || f.a.Handled != 1 || len(f.s.gets) != 4 {
			f.Fatal("retry did not apply committed item")
		}
		for i, delay := range []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second} {
			if f.s.times[i+1].Sub(f.s.times[i]) != delay {
				f.Fatal("wrong retry delay")
			}
		}
		r, w = io.Pipe()
		f.s.stream = r
		next := f.remoteFiles(2, proto.SmallFiles+1)
		next.Size = 0
		f.event(proto.State{Incoming: next})
		must(f.T, w.CloseWithError(io.ErrUnexpectedEOF))
		synctest.Wait()
		f.event(proto.State{})
		time.Sleep(4 * time.Second)
		synctest.Wait()
		if f.cb.writes != 1 || len(f.s.gets) != 5 {
			f.Fatal("retried vanished upload")
		}
	})
}

func TestSleepProbeAndAge(t *testing.T) {
	test(t, func(f *fixture) {
		f.s.manual = true
		f.copy(text("before"))
		elapsed := 10 * time.Minute
		f.sleep.Store(int64(elapsed))
		f.copy(files(f.file("after", 1)))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if f.s.pings != 1 || f.s.dials.Load() != 2 || len(f.s.puts) != 3 {
			f.Fatal("ping timeout did not reconnect")
		}
		for _, p := range f.s.puts[1:] {
			if p.Channel == proto.Text && p.Age < elapsed.Microseconds() {
				f.Fatal("lost sleep time")
			}
			if p.Channel == proto.Files && p.Age != (2*time.Second).Microseconds() {
				f.Fatal("copy did not wait for the replacement connection")
			}
		}
	})
}

func TestNetworkDuringBackoff(t *testing.T) {
	test(t, func(f *fixture) {
		f.disconnect()
		before := f.s.dials.Load()
		f.s.offline.Store(false)
		start := time.Now()
		f.network <- struct{}{}
		synctest.Wait()
		if f.s.dials.Load() != before+1 || time.Since(start) != 0 || f.a.conn == nil {
			f.Fatal("did not redial immediately")
		}

		// An attempt from the old network would still be waiting.
		f.disconnect()
		f.s.offline.Store(false)
		f.s.stuck.Store(true)
		time.Sleep(3 * time.Second)
		f.s.stuck.Store(false)
		f.network <- struct{}{}
		synctest.Wait()
		if f.a.conn == nil {
			f.Fatal("kept an attempt from the old network")
		}
	})
}

func TestSignalDuringSend(t *testing.T) {
	test(t, func(f *fixture) {
		f.command("pause")
		f.cb.Content = text("x")
		f.cb.readErr = func() error {
			f.cb.readErr = nil
			f.cb.changes <- struct{}{}
			return errors.New("owner changed")
		}
		f.command("send") // fails the test on an error
		if len(f.s.puts) != 1 || f.uploaded(0) != "x" {
			f.Fatal("not sent")
		}
	})
}

func TestSharedPairing(t *testing.T) {
	test(t, func(f *fixture) {
		before := f.s.dials.Load()
		f.s.stolen.Store(true) // Another agent takes every connection.
		f.s.conn.Close()
		time.Sleep(time.Minute)
		if n := f.s.dials.Load() - before; n < 3 || n > 8 {
			f.Fatal(n)
		}
	})
}

func TestTextDuringLargeUpload(t *testing.T) {
	test(t, func(f *fixture) {
		f.s.hold = make(chan struct{})
		f.copy(files(f.file("large", 2_000_000)))
		f.s.manual = true
		f.copy(text("waiting"))
		dials := f.s.dials.Load()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if f.s.dials.Load() != dials {
			f.Fatal("a slow answer cut the large upload")
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if f.s.dials.Load() != dials+1 {
			f.Fatal("a missing answer went unnoticed")
		}
	})
}

func TestPauseSurvivesRestart(t *testing.T) {
	test(t, func(f *fixture) {
		f.command("pause")
		f.cancel()
		synctest.Wait()
		f.start()
		f.copy(text("private"))
		if len(f.s.puts) != 0 || !f.a.Paused {
			f.Fatal("shared after a restart while paused")
		}
		f.command("resume")
		f.cancel()
		synctest.Wait()
		f.start()
		if f.copy(text("public")); len(f.s.puts) != 1 {
			f.Fatal("still paused")
		}
	})
}
