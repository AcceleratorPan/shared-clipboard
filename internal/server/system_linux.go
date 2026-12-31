package server

import (
	"os"

	"golang.org/x/sys/unix"
)

func openWatch(dir string) (*os.File, error) {
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil, err
	}
	watch := os.NewFile(uintptr(fd), "devices")
	if _, err = unix.InotifyAddWatch(fd, dir, unix.IN_DELETE|unix.IN_MOVED_FROM); err != nil {
		watch.Close()
		return nil, err
	}
	return watch, nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func openItem(path string) (*os.File, error) { return os.Open(path) }
