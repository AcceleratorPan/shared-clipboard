package bundle

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const maxList = 16 << 20

type entry struct {
	Path string `json:"p"`
	Dir  bool   `json:"d"`
	Size int64  `json:"s"`
	Time int64  `json:"m"`
	Exec bool   `json:"x"`

	local string
}

type Tree struct {
	Digest  string
	Names   []string
	Count   int
	RawSize int64
	Skipped int

	entries []entry
	list    []byte
}

var (
	ErrTooLarge = errors.New("files exceed size limit")
	ErrEmpty    = errors.New("no files to share")
	ErrChanged  = errors.New("files changed while they were being read")
)

func Scan(ctx context.Context, paths []string, limit int64) (*Tree, error) {
	t := &Tree{list: []byte{'['}}
	var names []string
	for _, p := range paths {
		names = append(names, filepath.Base(p))
	}
	type span struct{ start, end int }
	var roots []span
	for i, name := range namesFor(names, "linux") {
		root := filepath.Clean(paths[i])
		start := len(t.entries)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !utf8.ValidString(d.Name()) || strings.ContainsRune(d.Name(), '\\') ||
				(!d.IsDir() && !d.Type().IsRegular()) {
				t.Skipped++
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			e := entry{Path: name, Dir: info.IsDir(), Time: info.ModTime().UnixNano(), local: p}
			if !e.Dir {
				e.Size = info.Size()
				e.Exec = info.Mode()&0111 != 0
				if limit > 0 && e.Size > limit-t.RawSize {
					return ErrTooLarge
				}
				t.RawSize += e.Size
			}
			if p != root {
				sub, err := filepath.Rel(root, p)
				if err != nil {
					return err
				}
				e.Path += "/" + filepath.ToSlash(sub)
			}
			if len(t.entries) > 0 {
				t.list = append(t.list, ',')
			}
			data, _ := json.Marshal(e)
			if len(t.list)+len(data)+1 > maxList {
				return ErrTooLarge
			}
			t.list = append(t.list, data...)
			t.entries = append(t.entries, e)
			return nil
		})
		if err != nil {
			return nil, err
		}
		if len(t.entries) > start {
			roots = append(roots, span{start, len(t.entries)})
			t.Count++
			if len(t.Names) < 3 {
				t.Names = append(t.Names, name)
			}
		}
	}
	if t.Count == 0 {
		return t, ErrEmpty
	}
	t.list = append(t.list, ']')

	// WalkDir sorts each folder. Sort only the roots, preserving the transfer order.
	slices.SortFunc(roots, func(a, b span) int {
		return strings.Compare(t.entries[a.start].local, t.entries[b.start].local)
	})
	// Local paths keep apart files that differ only in content and place.
	h := sha256.New()
	for _, root := range roots {
		for _, e := range t.entries[root.start:root.end] {
			fmt.Fprintf(h, "%q %t %d %d\n", e.local, e.Dir, e.Size, e.Time)
		}
	}
	t.Digest = fmt.Sprintf("%x", h.Sum(nil))
	return t, nil
}

// MaxPayload returns the size of the payload if nothing can be compressed.
func (t *Tree) MaxPayload() int64 {
	raw := 4 + int64(len(t.list)) + t.RawSize
	return raw + 4*((raw+blockSize-1)/blockSize) + 4
}

func (t *Tree) Pack(ctx context.Context, dst io.Writer) error {
	w := NewWriter(dst)
	defer encoders.Put(w.encoder)
	w.ctx = ctx
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(t.list)))
	w.Write(head[:])
	if _, err := w.Write(t.list); err != nil {
		return err
	}
	for _, e := range t.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !e.Dir {
			if err := e.pack(w); err != nil {
				return err
			}
		}
	}
	return w.finish()
}

func (e entry) check(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() != e.Size || info.ModTime().UnixNano() != e.Time {
		return ErrChanged
	}
	return nil
}

func (e entry) pack(w *Writer) error {
	f, err := os.Open(e.local)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := e.check(f); err != nil {
		return err
	}
	for left := e.Size; left > 0; {
		n := min(left, int64(blockSize-w.used))
		if err := readFull(f, w.raw[w.used:w.used+int(n)]); err != nil {
			if err == io.ErrUnexpectedEOF {
				return ErrChanged
			}
			return err
		}
		if err := w.advance(int(n)); err != nil {
			return err
		}
		left -= n
	}
	return e.check(f)
}
