// A control line sets one-way microseconds and bytes/s (zero means unlimited).
// An empty line just reads the counters. Each reply is one JSON object.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"syscall"
	"time"
)

type profile struct {
	delay time.Duration
	rate  int64
}

type counters struct {
	bytes, writes atomic.Int64
}

var path atomic.Pointer[profile]
var connections atomic.Int64
var up, down counters

type chunk struct {
	data []byte
	due  time.Time
}

func forward(src, dst *net.TCPConn, count *counters, handshake bool) {
	// Keep reading during propagation, including while waiting for the handshake.
	queue := make(chan chunk, 128)
	go func() {
		defer close(queue)
		var finish time.Time
		for {
			buf := make([]byte, 32768)
			n, err := src.Read(buf)
			p := path.Load()
			arrival := time.Now().Add(p.delay)
			if handshake {
				arrival = arrival.Add(2 * p.delay)
				handshake = false
			}
			if arrival.After(finish) {
				finish = arrival
			}
			for n > 0 {
				size := n
				if p.rate > 0 {
					// Serialize in at most half a millisecond of link time.
					size = min(n, max(1, int(p.rate/2000)))
					finish = finish.Add(time.Duration(int64(size) * 1e9 / p.rate))
				}
				queue <- chunk{buf[:size], finish}
				buf, n = buf[size:], n-size
			}
			if err != nil {
				queue <- chunk{nil, finish}
				return
			}
		}
	}()
	defer dst.CloseWrite()
	for part := range queue {
		// Go timers can round a sub-millisecond wait up to a millisecond.
		for wait := time.Until(part.due); wait > 0; wait = time.Until(part.due) {
			ts := syscall.NsecToTimespec(int64(wait))
			syscall.Nanosleep(&ts, nil)
		}
		if part.data == nil {
			return
		}
		n, err := dst.Write(part.data)
		count.bytes.Add(int64(n))
		count.writes.Add(1)
		if err != nil {
			src.CloseRead()
			for range queue {
			}
			return
		}
	}
}

func relay(client *net.TCPConn) {
	defer client.Close()
	server, err := net.DialTCP("tcp4", nil, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8377})
	if err != nil {
		return
	}
	defer server.Close()
	done := make(chan struct{})
	go func() {
		forward(client, server, &up, true)
		close(done)
	}()
	forward(server, client, &down, false)
	<-done
}

func main() {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8378})
	if err != nil {
		panic(err)
	}
	go func() {
		for {
			client, err := listener.AcceptTCP()
			if err != nil {
				panic(err)
			}
			connections.Add(1)
			go relay(client)
		}
	}()
	out := json.NewEncoder(os.Stdout)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if line := in.Text(); line != "" {
			var delay, rate int64
			if _, err := fmt.Sscan(line, &delay, &rate); err != nil {
				panic(err)
			}
			path.Store(&profile{time.Duration(delay) * time.Microsecond, rate})
		}
		out.Encode(map[string]int64{
			"connections": connections.Load(),
			"up_bytes": up.bytes.Load(), "down_bytes": down.bytes.Load(),
			"up_writes": up.writes.Load(), "down_writes": down.writes.Load(),
		})
	}
}
