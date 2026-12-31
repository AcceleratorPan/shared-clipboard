package bundle

import (
	"fmt"
	"path"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

func windowsName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("<>:\"|?*", r) {
			return '_'
		}
		return r
	}, name)
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" ||
		len(base) == 4 && (base[:3] == "COM" || base[:3] == "LPT") && base[3] >= '1' && base[3] <= '9' {
		name = "_" + name
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		name = name[:len(name)-1] + "_"
	}
	return name
}

func namesFor(names []string, goos string) []string {
	key := func(s string) string {
		if goos == "darwin" || goos == "windows" {
			return cases.Fold().String(norm.NFC.String(s))
		}
		return s
	}
	// Reserve even the names later in the list before assigning suffixes.
	taken := make(map[string]bool)
	out := make([]string, len(names))
	for i, name := range names {
		if goos == "windows" {
			name = windowsName(name)
		}
		out[i] = name
		taken[key(name)] = false
	}
	next := make(map[string]int)
	for i, name := range out {
		k := key(name)
		if !taken[k] {
			taken[k] = true
			next[k] = 2
			continue
		}
		ext := path.Ext(name)
		for {
			s := fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), next[k], ext)
			next[k]++
			if _, exists := taken[key(s)]; !exists {
				out[i] = s
				taken[key(s)] = true
				break
			}
		}
	}
	return out
}
