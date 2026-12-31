package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync/atomic"
	"time"

	"sclip/internal/proto"
)

type Config struct {
	Addr     string `json:"addr"`
	Pin      []byte `json:"pin"`
	Name     string `json:"name"`
	DeviceID string `json:"device_id"`
	Token    string `json:"token"`
}

type Error struct{ Reply proto.Error }

func (e *Error) Error() string { return e.Reply.Error }

type Client struct {
	cfg Config
	tr  *http.Transport
}

var dialer = net.Dialer{
	Timeout: 10 * time.Second,
	KeepAliveConfig: net.KeepAliveConfig{
		Enable: true, Idle: time.Minute, Interval: 10 * time.Second, Count: 3,
	},
}

// HTTP reads and writes overlap. Either direction counts as progress.
type transfer struct {
	net.Conn
	idle atomic.Int64
}

func (c *transfer) progress() {
	c.SetDeadline(time.Now().Add(time.Duration(c.idle.Load())))
}

func (c *transfer) Read(p []byte) (int, error) {
	c.progress()
	return c.Conn.Read(p)
}

func (c *transfer) Write(p []byte) (int, error) {
	c.progress()
	return c.Conn.Write(p)
}

func New(cfg Config) *Client {
	host, _, _ := net.SplitHostPort(cfg.Addr)
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	tr := &http.Transport{
		Protocols:             &protocols,
		ExpectContinueTimeout: 10 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			c := &transfer{Conn: conn}
			c.idle.Store(int64(30 * time.Second))
			return c, nil
		},
		TLSClientConfig: &tls.Config{
			ServerName:                  host,
			MinVersion:                  tls.VersionTLS13,
			MaxVersion:                  tls.VersionTLS13,
			DynamicRecordSizingDisabled: true,
			ClientSessionCache:          tls.NewLRUClientSessionCache(4),
			InsecureSkipVerify:          true, // The pairing code pins the exact certificate.
			VerifyConnection: func(cs tls.ConnectionState) error {
				hash := sha256.Sum256(cs.PeerCertificates[0].Raw)
				if !bytes.Equal(hash[:], cfg.Pin) {
					return errors.New("server certificate does not match pairing code")
				}
				return nil
			},
		},
	}
	return &Client{cfg, tr}
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, "https://"+c.cfg.Addr+"/v1/"+path, body)
	if err != nil {
		return nil, err
	}
	if path != "pair" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	return req, nil
}

func responseError(res *http.Response) error {
	defer res.Body.Close()
	var e Error
	json.NewDecoder(res.Body).Decode(&e.Reply)
	e.Reply.Status = res.StatusCode
	return &e
}

func (c *Client) do(req *http.Request) (io.ReadCloser, error) {
	res, err := c.tr.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode/100 != 2 {
		return nil, responseError(res)
	}
	return res.Body, nil
}

func Pair(ctx context.Context, addr, code, name string) (Config, error) {
	raw, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil || len(raw) != 48 {
		return Config{}, errors.New("invalid pairing code")
	}
	cfg := Config{Addr: addr, Pin: raw[16:], Name: name}
	data, _ := json.Marshal(proto.PairRequest{Secret: base64.RawURLEncoding.EncodeToString(raw[:16]), Name: name})
	c := New(cfg)
	req, err := c.request(ctx, http.MethodPost, "pair", bytes.NewReader(data))
	if err != nil {
		return Config{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	body, err := c.do(req)
	if err != nil {
		return Config{}, err
	}
	defer body.Close()
	var reply proto.PairResponse
	err = json.NewDecoder(body).Decode(&reply)
	cfg.DeviceID, cfg.Token = reply.DeviceID, reply.Token
	return cfg, err
}

type Frame struct {
	proto.Message
	Data    []byte
	CopyAge func() int64
}

type Connection interface {
	Next() (proto.Message, []byte, time.Time, error)
	Heard() time.Time
	Write(...Frame) error
	Close() error
}

type control struct {
	*proto.Reader
	conn net.Conn
	w    *bufio.Writer
}

func (c *control) Close() error { return c.conn.Close() }

func (c *control) Write(frames ...Frame) error {
	for _, f := range frames {
		if f.CopyAge != nil {
			f.Age = f.CopyAge()
		}
		if err := proto.WriteFrame(c.w, f.Message, f.Data); err != nil {
			return err
		}
	}
	return c.w.Flush()
}

func (c *Client) Connect(ctx context.Context, handled int64, paused bool) (Connection, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := c.request(ctx, http.MethodGet, "connect", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "sclip")
	req.Header.Set(proto.HeaderHandled, strconv.FormatInt(handled, 10))
	req.Header.Set(proto.HeaderPaused, "0")
	if paused {
		req.Header.Set(proto.HeaderPaused, "1")
	}
	d := tls.Dialer{NetDialer: &dialer, Config: c.tr.TLSClientConfig}
	conn, err := d.DialContext(ctx, "tcp", c.cfg.Addr)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	r := bufio.NewReaderSize(conn, 16<<10)
	err = req.Write(conn)
	if err == nil {
		var res *http.Response
		res, err = http.ReadResponse(r, req)
		if err == nil {
			if res.StatusCode == http.StatusSwitchingProtocols {
				conn.SetDeadline(time.Time{})
				return &control{proto.NewReader(conn, r), conn, proto.NewWriter(conn, proto.FrameTimeout)}, nil
			}
			err = responseError(res)
		}
	}
	conn.Close()
	return nil, err
}

// stream lets net/http write a body of unknown length straight to the
// connection, in the pieces in which it is made.
type stream func(io.Writer) error

func (s stream) WriteTo(w io.Writer) (int64, error) { return 0, s(w) }
func (s stream) Read([]byte) (int, error)           { return 0, errors.ErrUnsupported }

// PutFiles calls write once the server accepts the copy. It may return while write still runs.
func (c *Client) PutFiles(ctx context.Context, m proto.Message, age func() int64, write func(io.Writer) error) (int64, error) {
	req, err := c.request(ctx, http.MethodPut, "files/"+m.ID, stream(write))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Expect", "100-continue")
	req.Header.Set(proto.HeaderSeq, strconv.FormatInt(m.Seq, 10))
	data, _ := json.Marshal(m.Meta)
	req.Header.Set(proto.HeaderMeta, base64.RawURLEncoding.EncodeToString(data))
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		conn := info.Conn.(*tls.Conn).NetConn().(*transfer)
		conn.idle.Store(int64(15 * time.Second))
		// GotConn runs after TLS and before the transport writes the headers.
		req.Header.Set(proto.HeaderAge, strconv.FormatInt(age(), 10))
	}}
	body, err := c.do(req.WithContext(httptrace.WithClientTrace(ctx, trace)))
	if err != nil {
		return 0, err
	}
	defer body.Close()
	var reply proto.OrderResponse
	err = json.NewDecoder(body).Decode(&reply)
	return reply.Order, err
}

func (c *Client) GetFiles(ctx context.Context, order int64) (io.ReadCloser, error) {
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		info.Conn.(*tls.Conn).NetConn().(*transfer).idle.Store(int64(30 * time.Second))
	}}
	req, err := c.request(httptrace.WithClientTrace(ctx, trace), http.MethodGet, "files/"+strconv.FormatInt(order, 10), nil)
	if err != nil {
		return nil, err
	}
	// net/http reports a missing final chunk or short Content-Length as ErrUnexpectedEOF.
	return c.do(req)
}
