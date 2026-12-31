package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"sclip/internal/proto"
)

type response struct {
	http.ResponseWriter
	status int
	body   any
	size   int64
}

func (w *response) json(status int, body any) {
	w.status, w.body = status, body
}

func (w *response) fail(status int, message string) {
	w.json(status, proto.Error{Error: message})
}

var stall = 30 * time.Second

func (s *Server) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	start := time.Now()
	w := &response{ResponseWriter: rw, status: 200}
	var id string
	route := "unknown"
	defer func() {
		if w.status == 101 {
			defer s.conns.Done() // Hijacked sockets never enter StateClosed.
		}
		if s.Verbose {
			s.Log.Info("request", "method", r.Method, "route", route, "status", w.status,
				"size", w.size, "ms", time.Since(start).Milliseconds(), "device", id[:min(8, len(id))])
		}
		if w.status == 500 {
			s.Log.Error("Request failed.", "route", route)
		}
	}()
	arg, files := strings.CutPrefix(r.URL.Path, "/v1/files/")
	switch {
	case files:
		route = "/v1/files"
	case r.URL.Path == "/v1/connect", r.URL.Path == "/v1/pair":
		route = r.URL.Path
	}
	if r.Method == "POST" && route == "/v1/pair" {
		http.NewResponseController(rw).SetReadDeadline(time.Now().Add(stall))
		id = s.pair(w, r)
	} else if d, ok := authenticate(s.Dir, r.Header.Get("Authorization")); !ok {
		w.fail(401, unauthorized().Error)
	} else {
		id = d.ID
		switch {
		case r.Method == "GET" && route == "/v1/connect":
			s.connect(w, r, d)
		case r.Method == "PUT" && files:
			m := proto.Message{ID: arg, Channel: proto.Files}
			var ageErr, seqErr error
			m.Age, ageErr = strconv.ParseInt(r.Header.Get(proto.HeaderAge), 10, 64)
			m.Seq, seqErr = strconv.ParseInt(r.Header.Get(proto.HeaderSeq), 10, 64)
			meta, err := encoding.DecodeString(r.Header.Get(proto.HeaderMeta))
			if ageErr != nil || seqErr != nil || err != nil || json.Unmarshal(meta, &m.Meta) != nil {
				w.fail(400, "Invalid upload headers.")
				break
			}
			s.put(d, m, start, nil, nil, w, r)
		case r.Method == "GET" && files:
			order, _ := strconv.ParseInt(arg, 10, 64)
			s.download(w, id, order)
		default:
			w.fail(404, "Unknown route.")
		}
	}
	if w.body != nil {
		if r.Body != http.NoBody && (w.status != 200 || r.ContentLength >= 0 && w.size != r.ContentLength) {
			w.Header().Set("Connection", "close")
			http.NewResponseController(rw).SetReadDeadline(time.Now())
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(w.status)
		json.NewEncoder(w).Encode(w.body)
	}
}

func (s *Server) pair(w *response, r *http.Request) string {
	const limit = 4096
	if r.ContentLength > limit {
		w.fail(413, "Pairing request is too large.")
		return ""
	}
	body := &io.LimitedReader{R: r.Body, N: limit + 1}
	dec := json.NewDecoder(body)
	var req proto.PairRequest
	valid := dec.Decode(&req) == nil && dec.Decode(new(any)) == io.EOF
	w.size = limit + 1 - body.N
	if body.N == 0 {
		w.fail(413, "Pairing request is too large.")
		return ""
	}
	if !valid || req.Name == "" || utf8.RuneCountInString(req.Name) > 64 ||
		strings.IndexFunc(req.Name, unicode.IsControl) >= 0 {
		w.fail(400, "Invalid pairing request or device name.")
		return ""
	}
	result, err := claim(s.Dir, req)
	if err == errPairing {
		w.fail(403, err.Error())
	} else if err != nil {
		w.fail(500, "Could not save the device.")
	} else {
		s.Log.Info("paired", "device", result.DeviceID[:8])
		w.json(200, result)
	}
	return result.DeviceID
}
