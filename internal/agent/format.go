package agent

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"sclip/internal/proto"
)

func clean(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, name)
}

func size(n int64) string {
	if n == 1 {
		return "1 byte"
	}
	if n < 1000 {
		return fmt.Sprintf("%d bytes", n)
	}
	unit, v := "KB", float64(n)/1000
	if v >= 1000 {
		unit, v = "MB", v/1000
	}
	if v >= 1000 {
		unit, v = "GB", v/1000
	}
	if unit == "KB" && v >= 10 {
		return fmt.Sprintf("%.0f KB", v)
	}
	s := fmt.Sprintf("%.1f", v)
	if unit != "KB" {
		s = strings.TrimSuffix(s, ".0")
	}
	return s + " " + unit
}

func textMessage(text string) string {
	n := utf8.RuneCountInString(text)
	if n == 1 {
		return "Text, 1 character"
	}
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return "Text, " + s + " characters"
}

func filesMessage(m *proto.FilesMeta, skipped int) string {
	name := clean(m.Names[0])
	if m.Count > 1 {
		name += fmt.Sprintf(" and %d more", m.Count-1)
	}
	msg := name + ", " + size(m.RawSize)
	if skipped == 1 {
		msg += ". 1 link or special file was skipped."
	} else if skipped > 1 {
		msg += fmt.Sprintf(". %d links or special files were skipped.", skipped)
	}
	return msg
}

func (a *agent) status() string {
	s := fmt.Sprintf("Server: %s\nDevice: %s\nConnected: %t\nPaused: %t", a.cfg.Addr, clean(a.cfg.Name), a.conn != nil, a.Paused)
	for _, ch := range []proto.Channel{proto.Text, proto.Files} {
		item := a.item(ch)
		s += "\n" + string(ch) + ": "
		if item == nil {
			s += "empty"
			continue
		}
		desc := "text, " + size(item.Size)
		if ch == proto.Files {
			desc = clean(strings.Join(item.Names, ", ")) + ", " + size(item.Size) + " (" + size(item.RawSize) + " unpacked)"
		}
		s += fmt.Sprintf("%s from %s, %s ago", desc, clean(item.DeviceName), time.Since(item.CreatedAt).Round(time.Second))
	}
	return s
}
