package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"sclip/internal/bundle"
	"sclip/internal/client"
	"sclip/internal/proto"
)

type entry struct {
	Path string `json:"p"`
	Dir  bool   `json:"d"`
	Size int    `json:"s"`
	Time int64  `json:"m"`
	Exec bool   `json:"x"`
	Data []byte `json:"-"`
}

func tree() []entry {
	return []entry{
		{Path: "猫 β.bin", Data: []byte("one\x00\xff")},
		{Path: "Фото", Dir: true},
		{Path: "Фото/空", Dir: true},
		{Path: "Фото/صور", Dir: true},
		{Path: "Фото/صور/東京", Dir: true},
		{Path: "Фото/صور/東京/run.sh", Data: []byte("#!/bin/sh\nexit 0\n"), Exec: true},
	}
}

func binaryFile(name string, mb int) []entry {
	data := make([]byte, mb*1_000_000)
	rand.Read(data)
	return []entry{{Path: name, Data: data}}
}

// Build the peer's list in memory. Its names need not coexist on this disk.
func encode(entries []entry) (*proto.FilesMeta, []byte) {
	meta := new(proto.FilesMeta)
	for i, e := range entries {
		entries[i].Size = len(e.Data)
		entries[i].Time = time.Now().UnixNano()
		meta.RawSize += int64(len(e.Data))
		if !strings.Contains(e.Path, "/") {
			meta.Names = append(meta.Names, e.Path)
			meta.Count++
		}
	}
	list, _ := json.Marshal(entries)
	var buf bytes.Buffer
	w := bundle.NewWriter(&buf)
	w.Write(binary.BigEndian.AppendUint32(nil, uint32(len(list))))
	w.Write(list)
	for _, e := range entries {
		w.Write(e.Data)
	}
	w.Close()
	return meta, buf.Bytes()
}

func (c *check) create(entries []entry) ([]string, error) {
	var paths []string
	for _, e := range entries {
		path := filepath.Join(c.dir, filepath.FromSlash(e.Path))
		if !strings.Contains(e.Path, "/") {
			paths = append(paths, path)
		}
		var err error
		switch {
		case e.Dir:
			err = os.Mkdir(path, 0700)
		case e.Exec:
			err = os.WriteFile(path, e.Data, 0755)
		default:
			err = os.WriteFile(path, e.Data, 0600)
		}
		if err != nil {
			return nil, errors.New("cannot create sample files")
		}
	}
	return paths, nil
}

func compare(paths []string, entries []entry) error {
	want := make(map[string]entry)
	for _, e := range entries {
		want[e.Path] = e
	}
	for _, root := range paths {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return errors.New("cannot read pasted tree")
			}
			rel, _ := filepath.Rel(filepath.Dir(root), path)
			name := filepath.ToSlash(rel)
			e, ok := want[name]
			if !ok || d.IsDir() != e.Dir || !e.Dir && !d.Type().IsRegular() {
				return errors.New("unexpected name or file type")
			}
			delete(want, name)
			if !e.Dir {
				got, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(got, e.Data) {
					return errors.New("file contents differ")
				}
				info, err := d.Info()
				if err != nil || runtime.GOOS != "windows" && (info.Mode()&0111 != 0) != e.Exec {
					return errors.New("executable bit differs")
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if len(want) != 0 {
		return fmt.Errorf("%d of %d sample files and folders missing", len(want), len(entries))
	}
	return nil
}

func incoming() string {
	cache, _ := os.UserCacheDir()
	return filepath.Join(cache, "sclip", "incoming")
}

func (c *check) pasted(files []entry) error {
	last := errors.New("no file list on the clipboard")
	err := c.until("timed out", func() bool {
		list, err := c.clip(c.ctx, "paths", "")
		if err != nil || list == "" {
			return false
		}
		paths := strings.Split(list, "\n")
		for _, p := range paths {
			if filepath.Dir(filepath.Dir(p)) != incoming() {
				return false
			}
		}
		last = compare(paths, files)
		return last == nil
	})
	if err != nil {
		return fmt.Errorf("pasted files: %w", errors.Join(err, last))
	}
	return nil
}

func (c *check) receiveTree() error {
	files := append(tree(),
		entry{Path: "Фото/A.txt", Data: []byte("upper")},
		entry{Path: "Фото/a.txt", Data: []byte("lower")},
		entry{Path: "Фото/a:b.txt", Data: []byte("colon")})
	meta, data := encode(files)
	if err := c.put(meta, data); err != nil {
		return err
	}
	if runtime.GOOS != "linux" {
		files[len(files)-2].Path = "Фото/a (2).txt"
		c.popups++
	}
	if runtime.GOOS == "windows" {
		files[len(files)-1].Path = "Фото/a_b.txt"
	}
	return c.pasted(files)
}

func (c *check) sendFiles(files []entry, manual bool) error {
	paths, err := c.create(files)
	if err != nil {
		return err
	}
	if err := c.sendPaths(paths, files, manual); err != nil {
		// Tell a copy that the agent missed from one that is not there.
		list, _ := c.clip(c.ctx, "paths", "")
		n := 0
		for _, p := range paths {
			if slices.Contains(strings.Split(list, "\n"), p) {
				n++
			}
		}
		return fmt.Errorf("%w (%s sees %d of %d copied items)", err, tool, n, len(paths))
	}
	return nil
}

func (c *check) sendPaths(paths []string, files []entry, manual bool) error {
	before := c.commits.Load()
	stream := !manual && len(files[0].Data) > proto.SmallFiles
	var release func()
	if stream {
		release = sync.OnceFunc(c.hold())
		defer release()
	}
	start := time.Now()
	if err := c.copy("files", strings.Join(paths, "\n")); err != nil {
		return err
	}
	if manual {
		if err := c.quiet(before); err != nil {
			return err
		}
		c.popups++ // Not shared
		if err := c.cli("send"); err != nil {
			return err
		}
	}
	f, err := c.wait("local files", func(f frame) bool {
		if f.at.Before(start) || f.State == nil {
			return false
		}
		if stream {
			return f.State.Incoming != nil
		}
		if manual {
			return f.State.Files != nil && f.State.Files.Names[0] == files[0].Path
		}
		return f.Channel == proto.Files
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(c.ctx, 25*time.Second)
	defer cancel()
	var src io.Reader = bytes.NewReader(f.data)
	item := f.State.Files
	if stream || manual {
		if stream {
			item = f.State.Incoming
		}
		body, err := client.New(c.cfg).GetFiles(ctx, item.Order)
		if err != nil {
			return errors.New("peer file download failed")
		}
		defer body.Close()
		src = body
		if stream {
			var first [1]byte
			if _, err := io.ReadFull(body, first[:]); err != nil || c.commits.Load() != before {
				return errors.New("peer saw no bytes before commit")
			}
			release()
			src = io.MultiReader(bytes.NewReader(first[:]), body)
		}
	}
	dir, err := os.MkdirTemp(c.dir, "peer-")
	if err != nil {
		return errors.New("cannot create peer folder")
	}
	got, _, err := bundle.Unpack(ctx, src, dir, item.RawSize, runtime.GOOS)
	if err != nil {
		return errors.New("peer could not unpack files")
	}
	c.popups++
	return compare(got, files)
}

func (c *check) receiveStream() error {
	files := binaryFile("in.bin", 10)
	meta, data := encode(files)
	m := c.putMessage(meta)
	ctx, cancel := context.WithTimeout(c.ctx, 25*time.Second)
	defer cancel()
	release := sync.OnceFunc(c.hold())
	defer release()
	before := c.commits.Load()
	done := make(chan error, 1)
	go func() {
		_, err := client.New(c.cfg).PutFiles(ctx, m, func() int64 { return 0 }, func(w io.Writer) error {
			_, err := w.Write(data)
			return err
		})
		done <- err
	}()
	err := c.until("agent saw no bytes before commit", func() bool {
		dirs, _ := os.ReadDir(incoming())
		for _, dir := range dirs {
			if !dir.IsDir() {
				continue
			}
			path := filepath.Join(incoming(), dir.Name())
			if _, err := os.Stat(path + ".part"); err != nil {
				continue
			}
			f, err := os.Open(filepath.Join(path, files[0].Path))
			if err == nil {
				var first [1]byte
				_, err = io.ReadFull(f, first[:])
				f.Close()
				return err == nil && first[0] == files[0].Data[0] && c.commits.Load() == before
			}
		}
		return false
	})
	release()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case upload := <-done:
		if upload != nil {
			return errors.New("peer file upload failed")
		}
	}
	if paste := c.pasted(files); paste != nil {
		return errors.Join(err, paste)
	}
	// A late echo of the streamed file must not be charged to the next copy.
	return errors.Join(err, c.quiet(before+1))
}
