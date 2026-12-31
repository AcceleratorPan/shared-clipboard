package clipboard

import (
	"bytes"
	"testing"
)

func TestWinformatDropFiles(t *testing.T) {
	got := dropFiles([]string{`C:\é`, `D:\😀`})
	want := []byte{
		20, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0,
		'C', 0, ':', 0, '\\', 0, 0xe9, 0, 0, 0,
		'D', 0, ':', 0, '\\', 0, 0x3d, 0xd8, 0, 0xde, 0, 0,
		0, 0,
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

func TestWinformatText(t *testing.T) {
	got := toWindowsText("a\nb\r\nc\rd")
	if got != "a\r\nb\r\nc\rd" {
		t.Fatalf("write got %q", got)
	}
	if s := fromWindowsText(got); s != "a\nb\nc\rd" {
		t.Fatalf("read got %q", s)
	}
}

func TestWinformatCut(t *testing.T) {
	for _, tc := range []struct {
		effect []byte
		cut    bool
	}{
		{[]byte{0, 0, 0, 0}, false},
		{[]byte{1, 0, 0, 0}, false},
		{[]byte{2, 0, 0, 0}, true},
		{[]byte{3, 0, 0, 0}, false},
		{[]byte{5, 0, 0, 0}, false},
		{nil, false},
	} {
		if isCut(tc.effect) != tc.cut {
			t.Errorf("effect %v, want Cut=%t", tc.effect, tc.cut)
		}
	}
}
