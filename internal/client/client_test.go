package client

import (
	"crypto/sha256"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResumedSessionChecksPin(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error("hijack failed")
			return
		}
		defer conn.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: sclip\r\n\r\n")
		rw.Flush()
	}))
	defer s.Close()
	hash := sha256.Sum256(s.Certificate().Raw)
	cfg := Config{Addr: strings.TrimPrefix(s.URL, "https://"), Pin: hash[:]}
	c := New(cfg)
	conn, err := c.Connect(t.Context(), 0, false)
	if err != nil {
		t.Fatal("initial connection failed")
	}
	conn.Close()

	cfg.Pin = make([]byte, sha256.Size)
	next := New(cfg)
	tc := next.tr.TLSClientConfig
	tc.ClientSessionCache = c.tr.TLSClientConfig.ClientSessionCache
	verify := tc.VerifyConnection
	var resumed bool
	tc.VerifyConnection = func(cs tls.ConnectionState) error {
		resumed = cs.DidResume
		return verify(cs)
	}
	if conn, err := next.Connect(t.Context(), 0, false); err == nil {
		conn.Close()
		t.Fatal("accepted wrong pin")
	}
	if !resumed {
		t.Fatal("did not verify a resumed session")
	}
}
