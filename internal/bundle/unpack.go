package bundle

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

func readList(r io.Reader) ([]entry, error) {
	var head [4]byte
	if err := readFull(r, head[:]); err != nil {
		return nil, err
	}
	size := int64(binary.BigEndian.Uint32(head[:]))
	if size > maxList {
		return nil, ErrFormat
	}
	data, err := io.ReadAll(io.LimitReader(r, size))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size {
		return nil, io.ErrUnexpectedEOF
	}
	var entries []entry
	if !utf8.Valid(data) || json.Unmarshal(data, &entries) != nil || entries == nil {
		return nil, ErrFormat
	}
	if len(entries) == 0 {
		return nil, ErrEmpty
	}
	return entries, nil
}

func plan(entries []entry, rawSize int64, goos string) (map[string]string, []string, int, error) {
	children := make(map[string][]string)
	dirs := []string{""}
	seen := make(map[string]bool)
	for _, e := range entries {
		parent, name := path.Split(e.Path)
		parent = strings.TrimSuffix(parent, "/")
		_, duplicate := seen[e.Path]
		if !fs.ValidPath(e.Path) || e.Path == "." || strings.ContainsAny(e.Path, "\\\x00") ||
			duplicate || parent != "" && !seen[parent] || e.Size < 0 {
			return nil, nil, 0, ErrFormat
		}
		if e.Size > rawSize {
			return nil, nil, 0, ErrTooLarge
		}
		rawSize -= e.Size
		seen[e.Path] = e.Dir
		children[parent] = append(children[parent], name)
		if e.Dir {
			dirs = append(dirs, e.Path)
		}
	}
	target := make(map[string]string)
	renamed := 0
	for _, dir := range dirs {
		for i, name := range namesFor(children[dir], goos) {
			src := children[dir][i]
			if src != name {
				renamed++
			}
			target[path.Join(dir, src)] = filepath.Join(target[dir], name)
		}
	}
	return target, children[""], renamed, nil
}

func Unpack(ctx context.Context, src io.Reader, dir string, rawSize int64, goos string) ([]string, int, error) {
	r := newReader(ctx, src)
	entries, err := readList(r)
	if err != nil {
		return nil, 0, err
	}
	target, names, renamed, err := plan(entries, rawSize, goos)
	if err != nil {
		return nil, 0, err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, 0, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		dst := target[e.Path]
		if e.Dir {
			if err := root.Mkdir(dst, 0755); err != nil {
				return nil, 0, err
			}
			continue
		}
		if err := extract(root, dst, e, r); err != nil {
			return nil, 0, err
		}
		when := time.Unix(0, e.Time)
		if err := root.Chtimes(dst, when, when); err != nil {
			return nil, 0, err
		}
	}
	if err := checkEnd(r); err != io.EOF {
		return nil, 0, err
	}
	// Creating children changes their parents' modification times.
	for _, e := range slices.Backward(entries) {
		if !e.Dir {
			continue
		}
		dst := target[e.Path]
		if err := root.Chmod(dst, 0755); err != nil {
			return nil, 0, err
		}
		when := time.Unix(0, e.Time)
		if err := root.Chtimes(dst, when, when); err != nil {
			return nil, 0, err
		}
	}
	for i, name := range names {
		names[i] = filepath.Join(dir, target[name])
	}
	return names, renamed, nil
}

func extract(root *os.Root, dst string, e entry, r *reader) error {
	mode := fs.FileMode(0644)
	if e.Exec {
		mode = 0755
	}
	out, err := root.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	for left := e.Size; left > 0 && err == nil; {
		var data []byte
		data, err = r.take(left)
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		if err == nil {
			_, err = out.Write(data)
			left -= int64(len(data))
		}
	}
	if err == nil {
		err = out.Chmod(mode)
	}
	return errors.Join(err, out.Close())
}
