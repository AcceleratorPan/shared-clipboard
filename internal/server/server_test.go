package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sclip/internal/proto"
)

type session struct {
	*testing.T
	srv    *Server
	cfg    Config
	addr   string
	client *http.Client
	stop   func()
	log    bytes.Buffer
}

func setup(t *testing.T) *session {
	h := &session{T: t}
	h.cfg = Config{
		Dir: t.TempDir(), Expire: time.Hour,
		Limits: Limits{FilesBudget: 500000, MaxFiles: 220000},
		Log:    slog.New(slog.NewTextHandler(&h.log, nil)),
	}
	h.client = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true},
		ExpectContinueTimeout: time.Second,
	}}
	t.Cleanup(h.client.CloseIdleConnections)
	return h
}

func (h *session) start() {
	s, err := New(h.cfg)
	if err != nil {
		h.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		h.Fatal(err)
	}
	h.srv = s
	h.addr = l.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, l) }()
	h.stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			h.Error(err)
		}
	})
	h.Cleanup(h.stop)
}

func meta(size int) string {
	b, _ := json.Marshal(proto.FilesMeta{Names: []string{"private.zip"}, Count: 1, RawSize: int64(size)})
	return encoding.EncodeToString(b)
}

func (h *session) request(method, route, token string, seq int64, data []byte) *http.Response {
	h.Helper()
	r, err := http.NewRequest(method, "https://"+h.addr+"/v1/"+route, bytes.NewReader(data))
	if err != nil {
		h.Fatal(err)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if method == "PUT" {
		r.Header.Set("Expect", "100-continue")
		r.Header.Set(proto.HeaderAge, "0")
		r.Header.Set(proto.HeaderSeq, strconv.FormatInt(seq, 10))
		if strings.HasPrefix(route, "files/") {
			r.Header.Set(proto.HeaderMeta, meta(len(data)))
		}
	}
	res, err := h.client.Do(r)
	if err != nil {
		h.Fatal(err)
	}
	return res
}

func (h *session) read(res *http.Response, want int) []byte {
	h.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		h.Fatalf("want %d, got %d (%s), err %v", want, res.StatusCode, b, err)
	}
	return b
}

func (h *session) secret() string {
	code, err := NewPairingCode(h.cfg.Dir)
	if err != nil {
		h.Fatal(err)
	}
	raw, err := encoding.DecodeString(code)
	if err != nil {
		h.Fatal(err)
	}
	return encoding.EncodeToString(raw[:16])
}

func (h *session) pair(secret, name string) *http.Response {
	data, _ := json.Marshal(proto.PairRequest{Secret: secret, Name: name})
	return h.request("POST", "pair", "", 0, data)
}

func (h *session) device(name string) string {
	var d proto.PairResponse
	if err := json.Unmarshal(h.read(h.pair(h.secret(), name), 200), &d); err != nil {
		h.Fatal(err)
	}
	return d.Token
}

func (h *session) raw() (*tls.Conn, *bufio.Reader) {
	c, err := tls.Dial("tcp", h.addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		h.Fatal(err)
	}
	h.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	return c, bufio.NewReader(c)
}

func (h *session) reply(rd *bufio.Reader, want int) {
	h.Helper()
	res, err := http.ReadResponse(rd, nil)
	if err != nil {
		h.Fatal(err)
	}
	h.read(res, want)
}

func (h *session) noTemp() {
	h.Helper()
	if paths, err := filepath.Glob(filepath.Join(h.cfg.Dir, "*.tmp")); err != nil || len(paths) > 0 {
		h.Fatal(paths, err)
	}
}

func TestPairing(t *testing.T) {
	h := setup(t)
	h.start()
	secret := h.secret()
	var wg sync.WaitGroup
	codes := make(chan int, 12)
	for range cap(codes) {
		wg.Go(func() {
			res := h.pair(secret, "desk")
			defer res.Body.Close()
			codes <- res.StatusCode
		})
	}
	wg.Wait()
	close(codes)
	var wins int
	for status := range codes {
		switch status {
		case 200:
			wins++
		case 403:
		default:
			t.Fatal(status)
		}
	}
	if wins != 1 {
		t.Fatal("successful claims", wins)
	}
	h.read(h.pair(secret, "again"), 403)
	expired := h.secret()
	raw, _ := encoding.DecodeString(expired)
	data, _ := json.Marshal(pairing{time.Now().Add(-time.Hour)})
	if err := save(filepath.Join(h.cfg.Dir, "pairings", digest(raw)+".json"), data); err != nil {
		t.Fatal(err)
	}
	h.read(h.pair(expired, "late"), 403)
	h.read(h.request("GET", "files/1", "../"+h.device("other"), 0, nil), 401)
}

func TestStalledPairing(t *testing.T) {
	old := stall
	stall = 50 * time.Millisecond
	t.Cleanup(func() { stall = old })
	h := setup(t)
	h.start()
	c, rd := h.raw()
	fmt.Fprintf(c, "POST /v1/pair HTTP/1.1\r\nHost: %s\r\nContent-Length: 100\r\n\r\n{", h.addr)
	h.reply(rd, 400)
	if _, err := rd.ReadByte(); err != io.EOF {
		t.Fatal("connection stayed open", err)
	}
}

func TestInvalidMetadata(t *testing.T) {
	h := setup(t)
	h.start()
	token := h.device("desk")
	for _, m := range []string{
		`{"names":[],"count":1,"raw_size":1}`,
		`{"names":["` + strings.Repeat("<", 9000) + `"],"count":1,"raw_size":1}`,
	} {
		c, rd := h.raw()
		fmt.Fprintf(c, "PUT /v1/files/%032x HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nSclip-Age: 0\r\nSclip-Seq: 1\r\nSclip-Meta: %s\r\nContent-Length: 1\r\nExpect: 100-continue\r\n\r\n",
			1, h.addr, token, encoding.EncodeToString([]byte(m)))
		h.reply(rd, 400)
	}
}

func TestUnfinishedFirstStart(t *testing.T) {
	h := setup(t)
	if err := os.WriteFile(filepath.Join(h.cfg.Dir, "key.pem"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.device("desk")
}

type control struct {
	*session
	c  *tls.Conn
	rd *proto.Reader
	w  *bufio.Writer
}

func (h *session) connect(token string, handled int64, paused bool) *control {
	c, rd := h.raw()
	pause := 0
	if paused {
		pause = 1
	}
	fmt.Fprintf(c, "GET /v1/connect HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: Upgrade\r\nUpgrade: sclip\r\nSclip-Handled: %d\r\nSclip-Paused: %d\r\n\r\n", h.addr, token, handled, pause)
	h.reply(rd, 101)
	deadline := time.AfterFunc(10*time.Second, func() { c.Close() })
	h.Cleanup(func() { deadline.Stop() })
	return &control{h, c, proto.NewReader(c, rd), bufio.NewWriter(c)}
}

func (p *control) send(m proto.Message, data []byte) {
	p.Helper()
	if err := proto.WriteFrame(p.w, m, data); err != nil {
		p.Fatal(err)
	}
	if err := p.w.Flush(); err != nil {
		p.Fatal(err)
	}
}

func (p *control) next(kind string) (proto.Message, []byte) {
	p.Helper()
	m, b, _, err := p.rd.Next()
	if err != nil || m.Type != kind {
		p.Fatalf("expected %s, got %s, %v", kind, m.Type, err)
	}
	return m, b
}

func (p *control) state() *proto.State {
	p.Helper()
	m, _ := p.next(proto.TypeState)
	return m.State
}

func id(n int64) string { return fmt.Sprintf("%032x", n) }

func put(seq int64) proto.Message {
	return proto.Message{Type: proto.TypePut, Channel: proto.Text, ID: id(seq), Seq: seq}
}

func (p *control) text(n int64, data []byte) int64 {
	p.Helper()
	p.send(put(n), data)
	m, _ := p.next(proto.TypeDone)
	if m.Error != nil || m.Order == 0 || m.ID != id(n) {
		p.Fatal(m)
	}
	st, b := p.next(proto.TypeState)
	if st.State.Text.Order != m.Order || st.Channel != "" || len(b) != 0 {
		p.Fatal("wrong state for sender")
	}
	return m.Order
}

func (h *session) files(token string, seq int64, data []byte) int64 {
	h.Helper()
	var reply proto.OrderResponse
	b := h.read(h.request("PUT", "files/"+id(seq), token, seq, data), 200)
	if err := json.Unmarshal(b, &reply); err != nil {
		h.Fatal(err)
	}
	return reply.Order
}

func (h *session) get(token string, order int64) *http.Response {
	h.Helper()
	return h.request("GET", "files/"+strconv.FormatInt(order, 10), token, 0, nil)
}

func (h *session) partial(token string, n int64, size int) (*tls.Conn, *bufio.Reader) {
	h.Helper()
	c, rd := h.raw()
	fmt.Fprintf(c, "PUT /v1/files/%s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nSclip-Age: 0\r\nSclip-Seq: %d\r\nSclip-Meta: %s\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n",
		id(n), h.addr, token, n, meta(size), size)
	h.reply(rd, 100)
	return c, rd
}

func TestControl(t *testing.T) {
	h := setup(t)
	h.start()
	a := h.connect(h.device("a"), 0, false)
	b := h.connect(h.device("b"), 0, false)
	a.state()
	b.state()
	body := []byte("first")
	n := a.text(1, body)
	m, data := b.next(proto.TypeState)
	if m.Channel != proto.Text || m.State.Text.Order != n || !bytes.Equal(data, body) {
		t.Fatal("missing text in state")
	}
	for _, covered := range []bool{false, true} {
		b.send(proto.Message{Type: proto.TypePause, Paused: true}, nil)
		b.send(proto.Message{Type: proto.TypePing}, nil)
		b.next(proto.TypePong)
		n = a.text(n, body)
		m, data = b.next(proto.TypeState)
		if m.State.Text.Order != n || m.Channel != "" || len(data) != 0 {
			t.Fatal("payload while paused")
		}
		var handled int64
		if covered {
			handled = n
		}
		b.send(proto.Message{Type: proto.TypePause, Order: handled}, nil)
		m, data = b.next(proto.TypeState)
		if covered && len(data) != 0 || !covered && !bytes.Equal(data, body) {
			t.Fatal("wrong payload on resume")
		}
	}
}

func TestTextReplacement(t *testing.T) {
	h := setup(t)
	h.start()
	token := h.device("a")
	order := h.files(token, 1, []byte("archive"))
	a := h.connect(token, 0, false)
	a.state()
	a.text(2, []byte("old"))
	n := a.text(3, []byte("new"))
	a.send(proto.Message{Type: proto.TypeGet, Channel: proto.Text, ID: id(4)}, nil)
	m, b := a.next(proto.TypeItem)
	if m.Item.Order != n || string(b) != "new" || string(h.read(h.get(token, order), 200)) != "archive" {
		t.Fatal("wrong items")
	}
	if paths, err := filepath.Glob(filepath.Join(h.cfg.Dir, "text*")); err != nil || len(paths) != 1 || filepath.Base(paths[0]) != "text.item" {
		t.Fatal(paths, err)
	}
}

func TestOrder(t *testing.T) {
	h := setup(t)
	h.start()
	a, b := h.device("first"), h.device("second")
	p := h.connect(a, 1<<61, false)
	p.state()
	n := p.text(3, []byte("one"))
	p.send(put(3), []byte("retry"))
	m, _ := p.next(proto.TypeDone)
	if m.Order != n || n <= 1<<61 {
		t.Fatal("order changed on retry or ignored handled")
	}
	p.send(put(2), []byte("late"))
	if m, _ := p.next(proto.TypeDone); m.Error == nil || m.Error.Status != 409 {
		t.Fatal("lower sequence won")
	}
	newer := put(4)
	newer.Age = 1000000
	p.send(newer, []byte("four"))
	m, _ = p.next(proto.TypeDone)
	if m.Order <= n {
		t.Fatal("higher sequence lost")
	}
	p.state()
	q := h.connect(b, 0, false)
	q.state()
	older := put(5)
	older.Age = 2000000
	q.send(older, []byte("old"))
	m, _ = q.next(proto.TypeDone)
	if m.Error == nil || m.Error.Status != 409 || m.Error.DeviceName != "first" || m.Error.DeviceID != a[:32] {
		t.Fatal("wrong conflict")
	}
	older.Age = -1
	q.send(older, nil)
	if m, _ := q.next(proto.TypeDone); m.Error == nil || m.Error.Status != 400 {
		t.Fatal("accepted negative age")
	}
}

func TestLiveDownload(t *testing.T) {
	for _, end := range []string{"commit", "break", "replace", "retry"} {
		t.Run(end, func(t *testing.T) {
			h := setup(t)
			h.start()
			a, b := h.device("sender"), h.device("reader")
			old := h.files(a, 1, []byte("keep"))
			p := h.connect(b, 0, false)
			p.state()
			c, rd := h.partial(a, 2, 140000)
			n := p.state().Incoming.Order
			res := h.get(b, n)
			defer res.Body.Close()
			first := bytes.Repeat([]byte("a"), 70000)
			c.Write(first)
			got := make([]byte, len(first))
			if _, err := io.ReadFull(res.Body, got); err != nil || !bytes.Equal(first, got) {
				t.Fatal("missing first part", err)
			}
			switch end {
			case "commit":
				c.Write(first)
				h.reply(rd, 200)
				if !bytes.Equal(h.read(res, 200), first) {
					t.Fatal("wrong tail")
				}
				h.read(h.get(b, old), 404)
			case "break":
				c.CloseWrite()
				h.reply(rd, 400)
				if string(h.read(h.get(b, old), 200)) != "keep" {
					t.Fatal("lost previous item")
				}
			default:
				seq := int64(3)
				if end == "retry" {
					seq = 2
				}
				next, reply := h.partial(a, seq, 140000)
				h.reply(rd, 409)
				st := p.state()
				if st.Incoming == nil {
					st = p.state()
				}
				if (st.Incoming.Order == n) != (end == "retry") {
					t.Fatal("wrong retry order")
				}
				data := bytes.Repeat([]byte("new!"), 35000)
				next.Write(data)
				h.reply(reply, 200)
				if !bytes.Equal(h.read(h.get(b, st.Incoming.Order), 200), data) {
					t.Fatal("replacement corrupted")
				}
			}
			if end != "commit" {
				if _, err := io.ReadAll(res.Body); err == nil {
					t.Fatal("live response was not cut")
				}
			}
			h.noTemp()
		})
	}
}

func TestConcurrentUploads(t *testing.T) {
	h := setup(t)
	h.start()
	token := h.device("desk")
	var wg sync.WaitGroup
	for seq := int64(1); seq <= 24; seq++ {
		wg.Go(func() {
			res := h.request("PUT", "files/"+id(seq), token, seq, []byte(id(seq)))
			defer res.Body.Close()
			if res.StatusCode != 409 && res.StatusCode != 200 {
				t.Error(res.Status)
			}
		})
	}
	wg.Wait()
	p := h.connect(token, 0, false)
	order := p.state().Files.Order
	if string(h.read(h.get(token, order), 200)) != id(24) {
		t.Fatal("highest sequence lost")
	}
	h.noTemp()
}

func TestEarlyRemoval(t *testing.T) {
	h := setup(t)
	h.cfg.Limits.FilesBudget = 220000
	h.start()
	token := h.device("desk")
	old := h.files(token, 1, make([]byte, 150000))
	p := h.connect(token, 0, false)
	p.state()
	c, rd := h.partial(token, 2, 150000)
	res := h.get(token, p.state().Incoming.Order)
	defer res.Body.Close()
	part := make([]byte, 10000)
	for sent := 10000; sent <= 150000; sent += 10000 {
		c.Write(part)
		if _, err := io.ReadFull(res.Body, part); err != nil {
			t.Fatal(err)
		}
		if sent == 60000 {
			h.read(h.get(token, old), 200)
		}
		if sent == 70000 {
			if p.state().Files != nil {
				t.Fatal("missing removal")
			}
			h.read(h.get(token, old), 404)
		}
		h.checkSpace()
	}
	h.reply(rd, 200)
	h.read(res, 200)
}

func (h *session) checkSpace() {
	h.Helper()
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	var size int64
	for _, name := range []string{"files.item", "files.item.tmp"} {
		if info, err := os.Stat(filepath.Join(h.cfg.Dir, name)); err == nil {
			size += info.Size()
		} else if !os.IsNotExist(err) {
			h.Fatal(err)
		}
	}
	seen := make(map[*blob]bool)
	for d := range h.srv.downloads {
		if d.stopped && !seen[d.blob] && d.blob.data == nil {
			seen[d.blob] = true
			size += d.blob.offset + d.blob.available + 4
		}
	}
	if size > h.cfg.Limits.FilesBudget {
		h.Fatal("file budget exceeded", size)
	}
}

func TestStalledDownload(t *testing.T) {
	h := setup(t)
	h.cfg.Limits = Limits{FilesBudget: 9 << 20, MaxFiles: 8 << 20}
	h.start()
	token := h.device("desk")
	a := h.files(token, 1, make([]byte, 8<<20))
	res := h.get(token, a)
	defer res.Body.Close()
	b := h.files(token, 2, []byte("replacement"))
	if string(h.read(h.get(token, b), 200)) != "replacement" {
		t.Fatal("replacement not stored")
	}
	c, rd := h.partial(token, 3, 2<<20)
	p := h.connect(token, 0, false)
	live := h.get(token, p.state().Incoming.Order)
	defer live.Body.Close()
	buf := make([]byte, 128<<10)
	for range 16 {
		c.Write(buf)
		if _, err := io.ReadFull(live.Body, buf); err != nil {
			t.Fatal(err)
		}
		h.checkSpace()
	}
	h.reply(rd, 200)
	// The connection can break within a TLS record, so the error varies.
	if _, err := io.Copy(io.Discard, res.Body); err == nil {
		t.Fatal("interrupted download looks complete")
	}
}

func TestRevocation(t *testing.T) {
	h := setup(t)
	h.cfg.Limits.FilesBudget = 220000
	h.start()
	a, b := h.device("a"), h.device("b")
	old := h.files(a, 1, make([]byte, 150000))
	p := h.connect(b, 0, false)
	p.state()
	c, rd := h.partial(b, 2, 120000)
	p.state()
	c.Write(make([]byte, 50000))
	until := time.Now().Add(time.Second)
	if err := Revoke(h.cfg.Dir, b[:32]); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(until)
	h.reply(rd, 401)
	p.c.SetReadDeadline(until)
	if _, err := p.c.Read(make([]byte, 1)); err == nil || time.Now().After(until) {
		t.Fatal("revoked connection not closed promptly")
	}
	token := h.device("c")
	c, rd = h.partial(token, 3, 120000)
	if err := Revoke(h.cfg.Dir, token[:32]); err != nil {
		t.Fatal(err)
	}
	c.Write(make([]byte, 120000))
	h.reply(rd, 401)
	h.read(h.get(a, old), 200)
	h.noTemp()
}

func TestControlReplacementAndSlowReader(t *testing.T) {
	old := writeTimeout
	writeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { writeTimeout = old })
	h := setup(t)
	h.start()
	token := h.device("slow")
	first := h.connect(token, 0, false)
	first.state()
	slow := h.connect(token, 0, false)
	slow.state()
	if _, _, _, err := first.rd.Next(); err == nil {
		t.Fatal("first connection stayed open")
	}
	fast := h.connect(h.device("fast"), 0, false)
	fast.state()
	fast.text(1, make([]byte, 3<<20))
	for i := range 4 {
		slow.send(proto.Message{Type: proto.TypeGet, ID: id(int64(i)), Channel: proto.Text}, nil)
	}
	fast.text(2, []byte("next"))
	until := time.Now().Add(3 * time.Second)
	for {
		h.srv.mu.Lock()
		gone := h.srv.peers[token[:32]] == nil
		h.srv.mu.Unlock()
		if gone {
			break
		}
		if time.Now().After(until) {
			t.Fatal("stalled device stayed connected")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRestart(t *testing.T) {
	h := setup(t)
	h.start()
	token := h.device("desk")
	files := h.files(token, 1, []byte("original"))
	p := h.connect(token, 1<<61, false)
	p.state()
	n := p.text(2, []byte("text"))
	h.stop()
	if err := os.WriteFile(filepath.Join(h.cfg.Dir, "partial.tmp"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.noTemp()
	if string(h.read(h.get(token, files), 200)) != "original" {
		t.Fatal("missing files")
	}
	q := h.connect(h.device("other"), 0, false)
	st, data := q.next(proto.TypeState)
	if st.State.Text.Order != n || string(data) != "text" || q.text(3, []byte("new")) <= n {
		t.Fatal("restart lost text or order")
	}
	h.stop()
	path := filepath.Join(h.cfg.Dir, "files.item")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)-5] ^= 1
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.read(h.get(token, files), 404)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("corrupt file retained")
	}
	h.stop()
	h.cfg.Expire = time.Nanosecond
	h.start()
	if h.connect(token, 0, false).state().Text != nil {
		t.Fatal("retained expired text")
	}
}

func TestExpiry(t *testing.T) {
	h := setup(t)
	h.cfg.Expire = 250 * time.Millisecond
	h.start()
	a := h.connect(h.device("desk"), 0, false)
	a.state()
	a.text(1, []byte("short lived"))
	if a.state().Text != nil {
		t.Fatal("missing expiry event")
	}
}

func TestLogPrivacy(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		h := setup(t)
		h.cfg.Verbose = verbose
		h.start()
		secret := h.secret()
		var d proto.PairResponse
		if err := json.Unmarshal(h.read(h.pair(secret, "private-device"), 200), &d); err != nil {
			t.Fatal(err)
		}
		n := h.files(d.Token, 1, []byte("private-content"))
		h.read(h.get(d.Token, n), 200)
		p := h.connect(d.Token, 0, false)
		p.state()
		p.text(2, []byte("private-content"))
		h.stop()
		logs := h.log.String()
		if strings.Contains(logs, "msg=request") != verbose || strings.Count(logs, "msg=commit") != map[bool]int{true: 2}[verbose] {
			t.Fatal("wrong log verbosity")
		}
		for _, private := range []string{"private-content", "private.zip", "private-device", id(1), id(2), d.DeviceID, d.Token, d.Token[33:], secret} {
			if strings.Contains(logs, private) {
				t.Fatal("log disclosed private data")
			}
		}
	}
}

func TestFilesTransports(t *testing.T) {
	h := setup(t)
	h.start()
	token := h.device("desk")
	a := h.connect(token, 0, false)
	b := h.connect(h.device("other"), 0, false)
	a.state()
	b.state()
	m := put(1)
	m.Channel = proto.Files
	m.Meta = &proto.FilesMeta{Names: []string{"example"}, Count: 1, RawSize: 3}
	a.send(m, []byte("one"))
	done, _ := a.next(proto.TypeDone)
	state, data := b.next(proto.TypeState)
	if state.Channel != proto.Files || state.State.Files.Order != done.Order || string(data) != "one" {
		t.Fatal("wrong inline file")
	}
	a.state()
	c, rd := h.raw()
	fmt.Fprintf(c, "PUT /v1/files/%s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nSclip-Age: 0\r\nSclip-Seq: 2\r\nSclip-Meta: %s\r\nTransfer-Encoding: chunked\r\n\r\n3\r\ntwo\r\n0\r\n\r\n", id(2), h.addr, token, meta(3))
	h.reply(rd, 200)
	for {
		state, data = b.next(proto.TypeState)
		if state.State.Incoming == nil {
			break
		}
	}
	order := state.State.Files.Order
	if len(data) != 0 || string(h.read(h.get(token, order), 200)) != "two" || h.files(token, 2, []byte("retry")) != order {
		t.Fatal("wrong chunked payload or retry order")
	}
}
