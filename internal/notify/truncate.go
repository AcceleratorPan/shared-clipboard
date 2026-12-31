package notify

import "unicode/utf16"

func truncate(s string, n int) []uint16 {
	var units []uint16
	for _, r := range s {
		if len(units)+utf16.RuneLen(r) > n {
			break
		}
		units = utf16.AppendRune(units, r)
	}
	return units
}
