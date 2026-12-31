//go:build !windows

package bundle

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSkipSpecial(t *testing.T) {
	dir := t.TempDir()
	paths := []string{}
	for _, name := range []string{"link", "parent", "fifo", "socket", `a\b`} {
		paths = append(paths, filepath.Join(dir, name))
	}
	must(t, os.Symlink("missing", paths[0]))
	must(t, os.Symlink(".", paths[1]))
	must(t, unix.Mkfifo(paths[2], 0600))
	l, err := net.Listen("unix", paths[3])
	must(t, err)
	defer l.Close()
	must(t, os.WriteFile(paths[4], nil, 0600))
	s, err := Scan(t.Context(), []string{dir}, 0)
	must(t, err)
	if s.Skipped != 5 || s.Count != 1 {
		t.Fatal(s)
	}
	s, err = Scan(t.Context(), paths, 0)
	if !errors.Is(err, ErrEmpty) || s.Skipped != 5 {
		t.Fatal(s, err)
	}
}
