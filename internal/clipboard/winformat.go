package clipboard

import (
	"encoding/binary"
	"strings"
	"unicode/utf16"
)

func dropFiles(paths []string) []byte {
	block := make([]byte, 20)
	block[0] = 20 // DROPFILES.pFiles
	block[16] = 1 // fWide
	for _, path := range paths {
		for _, u := range utf16.Encode([]rune(path)) {
			block = binary.LittleEndian.AppendUint16(block, u)
		}
		block = append(block, 0, 0)
	}
	return append(block, 0, 0)
}

func fromWindowsText(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func toWindowsText(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.ReplaceAll(fromWindowsText(s), "\n", "\r\n")
}

func isCut(effect []byte) bool {
	return len(effect) >= 4 && binary.LittleEndian.Uint32(effect)&3 == 2
}
