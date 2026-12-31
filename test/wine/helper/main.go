//go:build windows

package main

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user   = windows.NewLazySystemDLL("user32.dll")
	kernel = windows.NewLazySystemDLL("kernel32.dll")
)

func call(dll *windows.LazyDLL, name string, args ...uintptr) uintptr {
	v, _, err := dll.NewProc(name).Call(args...)
	if v == 0 {
		panic(fmt.Errorf("%s: %w", name, err))
	}
	return v
}

func ptr(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		panic(err)
	}
	return p
}

func put(id uintptr, data []byte) {
	h := call(kernel, "GlobalAlloc", 2, uintptr(len(data)))
	p := call(kernel, "GlobalLock", h)
	copy(unsafe.Slice((*byte)(unsafe.Pointer(p)), len(data)), data)
	kernel.NewProc("GlobalUnlock").Call(h)
	if r, _, err := user.NewProc("SetClipboardData").Call(id, h); r == 0 {
		kernel.NewProc("GlobalFree").Call(h)
		panic(err)
	}
}

func dword(name string, value uint32) {
	id := call(user, "RegisterClipboardFormatW", uintptr(unsafe.Pointer(ptr(name))))
	put(id, binary.LittleEndian.AppendUint32(nil, value))
}

func dump() {
	var id uintptr
	for {
		id, _, _ = user.NewProc("EnumClipboardFormats").Call(id)
		if id == 0 {
			return
		}
		name := map[uintptr]string{1: "CF_TEXT", 7: "CF_OEMTEXT", 13: "CF_UNICODETEXT", 15: "CF_HDROP", 16: "CF_LOCALE"}[id]
		if id >= 0xc000 {
			var buf [256]uint16
			call(user, "GetClipboardFormatNameW", id, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			name = windows.UTF16ToString(buf[:])
		} else if name == "" {
			name = fmt.Sprint(id)
		}
		h := call(user, "GetClipboardData", id)
		n := call(kernel, "GlobalSize", h)
		p := call(kernel, "GlobalLock", h)
		fmt.Printf("%s=%x\n", name, unsafe.Slice((*byte)(unsafe.Pointer(p)), n))
		kernel.NewProc("GlobalUnlock").Call(h)
	}
}

func main() {
	if os.Args[1] == "apis" {
		for dll, names := range map[string][]string{
			"iphlpapi.dll": {"NotifyAddrChange", "CancelIPChangeNotify"},
			"powrprof.dll": {"PowerRegisterSuspendResumeNotification", "PowerUnregisterSuspendResumeNotification"},
			"kernel32.dll": {"GetTickCount64", "QueryUnbiasedInterruptTime"},
		} {
			lib := windows.NewLazySystemDLL(dll)
			for _, name := range names {
				if lib.NewProc(name).Find() != nil {
					fmt.Println(name)
				}
			}
		}
		return
	}

	runtime.LockOSThread()
	hwnd := call(user, "CreateWindowExW", 0, uintptr(unsafe.Pointer(ptr("STATIC"))), 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	defer call(user, "DestroyWindow", hwnd)
	if os.Args[1] == "burst" {
		var freq, start, end int64
		call(kernel, "QueryPerformanceFrequency", uintptr(unsafe.Pointer(&freq)))
		call(kernel, "QueryPerformanceCounter", uintptr(unsafe.Pointer(&start)))
		for digit := byte('1'); digit <= '3'; digit++ {
			call(user, "OpenClipboard", hwnd)
			call(user, "EmptyClipboard")
			put(13, []byte{digit, 0, 0, 0})
			call(user, "CloseClipboard")
		}
		call(kernel, "QueryPerformanceCounter", uintptr(unsafe.Pointer(&end)))
		fmt.Println((end - start) * 1_000_000 / freq)
		return
	}
	call(user, "OpenClipboard", hwnd)
	defer call(user, "CloseClipboard")

	switch os.Args[1] {
	case "dump":
		dump()
	case "hold":
		fmt.Println("open")
		time.Sleep(500 * time.Millisecond)
	case "text", "exclude", "history", "slow":
		b, err := hex.DecodeString(os.Args[2])
		if err != nil {
			panic(err)
		}
		call(user, "EmptyClipboard")
		put(13, b)
		switch os.Args[1] {
		case "exclude":
			dword("ExcludeClipboardContentFromMonitorProcessing", 1)
		case "history":
			dword("CanIncludeInClipboardHistory", 0)
		case "slow":
			time.Sleep(300 * time.Millisecond)
		}
	case "files":
		effect, err := strconv.ParseUint(os.Args[2], 10, 32)
		if err != nil {
			panic(err)
		}
		data := make([]byte, 20)
		data[0], data[16] = 20, 1 // DROPFILES.pFiles, fWide
		for _, u := range utf16.Encode([]rune(strings.Join(os.Args[3:], "\x00") + "\x00\x00")) {
			data = binary.LittleEndian.AppendUint16(data, u)
		}
		call(user, "EmptyClipboard")
		put(15, data)
		dword("Preferred DropEffect", uint32(effect))
	}
}
