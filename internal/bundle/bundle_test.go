package bundle

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type watchingReader struct {
	io.Reader
	first string
	seen  bool
}

func (r *watchingReader) Read(p []byte) (int, error) {
	data, _ := os.ReadFile(r.first)
	n, err := r.Reader.Read(p)
	if n > 0 && string(data) == "hello" {
		r.seen = true
	}
	return n, err
}

func TestRoundTrip(t *testing.T) {
	src := filepath.Join(t.TempDir(), "你好")
	sub := filepath.Join(src, "Привіт")
	empty := filepath.Join(sub, "فارسی")
	exe := filepath.Join(sub, "🙂")
	last := filepath.Join(sub, "🙃")
	contents := bytes.Repeat([]byte("abc"), blockSize)
	must(t, os.MkdirAll(empty, 0755))
	must(t, os.WriteFile(exe, []byte("hello"), 0755))
	must(t, os.WriteFile(last, contents, 0644))
	when := time.Unix(1700000001, 123456789)
	for _, p := range []string{src, sub, empty, exe, last} {
		must(t, os.Chtimes(p, when, when))
	}
	tree, err := Scan(t.Context(), []string{src}, 0)
	must(t, err)
	dst := t.TempDir()
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		pw.CloseWithError(tree.Pack(t.Context(), pw))
	}()
	r := &watchingReader{Reader: pr, first: filepath.Join(dst, "你好", "Привіт", "🙂")}
	top, _, err := Unpack(t.Context(), r, dst, tree.RawSize, "linux")
	must(t, err)
	if !r.seen {
		t.Fatal("first file was not complete while bytes were still arriving")
	}
	if tree.RawSize != 5+int64(len(contents)) || len(top) != 1 || top[0] != filepath.Join(dst, "你好") {
		t.Fatal(tree.RawSize, top)
	}
	for _, p := range []string{src, sub, empty, exe, last} {
		rel, err := filepath.Rel(filepath.Dir(src), p)
		must(t, err)
		info, err := os.Stat(filepath.Join(dst, rel))
		must(t, err)
		mode := fs.FileMode(0755)
		if p == last {
			mode = 0644
		}
		if !info.ModTime().Equal(when) || info.Mode().Perm() != mode || info.IsDir() != (p != exe && p != last) {
			t.Fatal(info)
		}
	}
	data, err := os.ReadFile(filepath.Join(top[0], "Привіт", "🙃"))
	must(t, err)
	if !bytes.Equal(data, contents) {
		t.Fatal("last file differs")
	}
	got, err := Scan(t.Context(), top, 0)
	must(t, err)
	again, err := Scan(t.Context(), top, 0)
	must(t, err)
	// Files that agree in name, size and time may still differ in content.
	if got.Digest != again.Digest || got.Digest == tree.Digest {
		t.Fatal(got.Digest, again.Digest, tree.Digest)
	}
}

func TestSameTopName(t *testing.T) {
	var paths []string
	for _, text := range []string{"1", "2"} {
		p := filepath.Join(t.TempDir(), "a.txt")
		must(t, os.WriteFile(p, []byte(text), 0644))
		paths = append(paths, p)
	}
	var b bytes.Buffer
	s, err := Scan(t.Context(), paths, 0)
	must(t, err)
	must(t, s.Pack(t.Context(), &b))
	top, _, err := Unpack(t.Context(), &b, t.TempDir(), 2, "linux")
	must(t, err)
	if !slices.Equal(s.Names, []string{"a.txt", "a (2).txt"}) || len(top) != 2 {
		t.Fatal(s.Names, top)
	}
	for i, name := range s.Names {
		data, err := os.ReadFile(top[i])
		must(t, err)
		if filepath.Base(top[i]) != name || string(data) != []string{"1", "2"}[i] {
			t.Fatal(top[i], string(data))
		}
	}
}

func TestChanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "file")
	must(t, os.WriteFile(p, []byte("abc"), 0644))
	tree, err := Scan(t.Context(), []string{p}, 0)
	must(t, err)
	when := time.Unix(1700000001, 0)
	must(t, os.Chtimes(p, when, when))
	if err := tree.Pack(t.Context(), io.Discard); err != ErrChanged {
		t.Fatal(err)
	}
	must(t, os.WriteFile(p, nil, 0644))
	if err := tree.Pack(t.Context(), io.Discard); err != ErrChanged {
		t.Fatal(err)
	}
}

func files(list, data string) io.Reader {
	raw := binary.BigEndian.AppendUint32(nil, uint32(len(list)))
	return bytes.NewReader(EncodeText(string(raw) + list + data))
}

func TestInvalidEntries(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "dst")
	must(t, os.Mkdir(dir, 0700))
	for _, name := range []string{"", ".", "..", "../x", "/x", "a/", "a//b", "a/./b", "a/../b", `a\b`, "a\x00b", "a..b"} {
		list, err := json.Marshal([]entry{{Path: name}})
		must(t, err)
		_, _, err = Unpack(t.Context(), files(string(list), ""), dir, 0, "linux")
		if (err == nil) != (name == "a..b") {
			t.Fatalf("%q: %v", name, err)
		}
	}
	must(t, os.Symlink(parent, filepath.Join(dir, "link")))
	_, _, err := Unpack(t.Context(), files(`[{"p":"link","d":true},{"p":"link/x"}]`, ""), dir, 0, "linux")
	if err == nil {
		t.Fatal("followed link")
	}
	if _, err := os.Stat(filepath.Join(parent, "x")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("entry escaped")
	}
}

func TestMalformedList(t *testing.T) {
	for _, tt := range []struct {
		list string
		want error
	}{
		{`[`, ErrFormat},
		{"[{\"p\":\"\xff\"}]", ErrFormat},
		{`[{"p":"a"},{"p":"a"}]`, ErrFormat},
		{`[{"p":"a"},{"p":"a/b"}]`, ErrFormat},
		{`[{"p":"a/b"}]`, ErrFormat},
		{`[{"p":"a/b"},{"p":"a","d":true}]`, ErrFormat},
		{`[{"p":"a"},{"p":"b","s":-1}]`, ErrFormat},
		{`[{"p":"a","s":2},{"p":"b","s":1}]`, ErrTooLarge},
	} {
		dir := t.TempDir()
		_, _, err := Unpack(t.Context(), files(tt.list, ""), dir, 2, "linux")
		if err != tt.want {
			t.Fatalf("%q: got %v, want %v", tt.list, err, tt.want)
		}
		entries, err := os.ReadDir(dir)
		must(t, err)
		if len(entries) != 0 {
			t.Fatal("created entries before validation")
		}
	}
	head := binary.BigEndian.AppendUint32(nil, maxList+1)
	for _, r := range []io.Reader{
		bytes.NewReader(EncodeText(string(head))),
		files(`[{"p":"a","s":1}]`, "ab"),
	} {
		if _, _, err := Unpack(t.Context(), r, t.TempDir(), 1, "linux"); err != ErrFormat {
			t.Fatal(err)
		}
	}
}

func TestNames(t *testing.T) {
	names := []string{"CON", "nul.txt", "COM1 .txt", "a:b", "a_b", "x.", "x ", "README", "readme", "é", "e\u0301", "A.txt", "a.txt", "a (2).txt"}
	for _, tt := range []struct {
		os   string
		want []string
	}{
		{"windows", []string{"_CON", "_nul.txt", "_COM1 .txt", "a_b", "a_b (2)", "x_", "x_ (2)", "README", "readme (2)", "é", "e\u0301 (2)", "A.txt", "a (3).txt", "a (2).txt"}},
		{"darwin", []string{"CON", "nul.txt", "COM1 .txt", "a:b", "a_b", "x.", "x ", "README", "readme (2)", "é", "e\u0301 (2)", "A.txt", "a (3).txt", "a (2).txt"}},
		{"linux", names},
	} {
		if got := namesFor(names, tt.os); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %q", tt.os, got)
		}
	}
}
