//go:build !linux

package server

import "os"

// The server runs on Linux. Other systems need it only for test/native, which
// never revokes a device and does not have to survive a power failure.
type idleWatch chan struct{}

func openWatch(string) (idleWatch, error) { return make(idleWatch), nil }

func (w idleWatch) Read([]byte) (int, error) {
	<-w
	return 0, os.ErrClosed
}

func (w idleWatch) Close() error {
	close(w)
	return nil
}

func syncDir(string) error { return nil }
