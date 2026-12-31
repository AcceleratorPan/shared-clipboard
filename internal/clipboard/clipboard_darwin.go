package clipboard

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"sclip/internal/netwatch"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	utf8Encoding          = 4 // NSUTF8StringEncoding
	combinedSession int32 = 0
	anyInput              = ^uint32(0)
)

var (
	idleSeconds func(int32, uint32) float64

	poolClass, stringClass, arrayClass, urlClass objc.ID
	pasteboard, urlClasses, urlOptions           objc.ID
	plainText, fileType, concealed, transient    objc.ID

	selNew, drain, alloc, initBytes, autorelease, byteLength, utf8String objc.SEL
	changeCount, clearContents, types, contains, pasteboardItems         objc.SEL
	count, objectAtIndex, array, addObject                               objc.SEL
	readObjects, filePathURL, pathSelector, stringForType                objc.SEL
	setString, fileURL, writeObjects                                     objc.SEL
)

func class(name string) objc.ID {
	return objc.ID(objc.GetClass(name))
}

var loadAppKit = sync.OnceValue(func() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	lib, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_GLOBAL|purego.RTLD_LAZY)
	if err != nil {
		return err
	}
	addr, err := purego.Dlsym(lib, "NSPasteboardURLReadingFileURLsOnlyKey")
	if err != nil {
		return err
	}
	// The exported symbol is the address of an NSString pointer.
	key := *(**objc.ID)(unsafe.Pointer(&addr))
	cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_GLOBAL|purego.RTLD_LAZY)
	if err != nil {
		return err
	}
	fn, err := purego.Dlsym(cg, "CGEventSourceSecondsSinceLastEventType")
	if err != nil {
		return err
	}
	purego.RegisterFunc(&idleSeconds, fn)

	sel := objc.RegisterName
	poolClass = class("NSAutoreleasePool")
	selNew, drain = sel("new"), sel("drain")
	pool := poolClass.Send(selNew)
	defer pool.Send(drain)

	stringClass = class("NSString")
	arrayClass = class("NSMutableArray")
	urlClass = class("NSURL")
	alloc = sel("alloc")
	initBytes = sel("initWithBytes:length:encoding:")
	autorelease = sel("autorelease")
	byteLength = sel("lengthOfBytesUsingEncoding:")
	utf8String = sel("UTF8String")
	changeCount = sel("changeCount")
	clearContents = sel("clearContents")
	types = sel("types")
	contains = sel("containsObject:")
	pasteboardItems = sel("pasteboardItems")
	count = sel("count")
	objectAtIndex = sel("objectAtIndex:")
	array = sel("array")
	addObject = sel("addObject:")
	readObjects = sel("readObjectsForClasses:options:")
	filePathURL = sel("filePathURL")
	pathSelector = sel("path")
	stringForType = sel("stringForType:")
	setString = sel("setString:forType:")
	fileURL = sel("fileURLWithPath:isDirectory:")
	writeObjects = sel("writeObjects:")

	// Shared by all Clipboard values for the lifetime of the process.
	retain := sel("retain")
	pasteboard = class("NSPasteboard").Send(sel("generalPasteboard")).Send(retain)
	plainText = nsString("public.utf8-plain-text").Send(retain)
	fileType = nsString("public.file-url").Send(retain)
	concealed = nsString("org.nspasteboard.ConcealedType").Send(retain)
	transient = nsString("org.nspasteboard.TransientType").Send(retain)
	urlClasses = class("NSArray").Send(sel("arrayWithObject:"), urlClass).Send(retain)
	yes := class("NSNumber").Send(sel("numberWithBool:"), true)
	urlOptions = class("NSDictionary").Send(sel("dictionaryWithObject:forKey:"), yes, *key).Send(retain)
	return nil
})

type macClipboard struct {
	mu             sync.Mutex
	own, signalled int
	done           chan struct{}
}

func New() (Clipboard, error) {
	if err := loadAppKit(); err != nil {
		return nil, err
	}
	return &macClipboard{own: -1, signalled: -1, done: make(chan struct{})}, nil
}

func (c *macClipboard) withPasteboard(fn func(objc.ID) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		return os.ErrClosed
	default:
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := poolClass.Send(selNew)
	defer pool.Send(drain)
	return fn(pasteboard)
}

// view tells whether a copy is still being written. The change count does not:
// it moves when a program clears the pasteboard, before the program writes the
// items one after the other.
type view struct {
	items, types uint // types of the last item
	files        bool
}

func look(pb objc.ID) view {
	items := pb.Send(pasteboardItems)
	n := objc.Send[uint](items, count)
	if n == 0 {
		return view{}
	}
	t := items.Send(objectAtIndex, n-1).Send(types)
	return view{n, objc.Send[uint](t, count), objc.Send[bool](t, contains, fileType)}
}

func (c *macClipboard) Watch(ctx context.Context) (<-chan struct{}, error) {
	changes := make(chan struct{}, 1)
	last := -1
	var changed, since time.Time // of the latest copy, and of its latest view
	var seen, sent view
	var delay time.Duration
	poll := func(pb objc.ID) error {
		netwatch.Tick()
		// NSInteger has the same width as ID. Send reuses the bound msgSend.
		if now := int(pb.Send(changeCount)); now != last {
			changed = time.Time{}
			if last != -1 && now != c.own {
				changed = time.Now()
			}
			last, since, seen, sent = now, changed, view{}, view{}
		}
		// Signal a copy when it has stopped growing, and again if it grows later.
		if age := time.Since(changed); age < 5*time.Second {
			if v := look(pb); v != seen {
				seen, since = v, time.Now()
			}
			quiet := 30 * time.Millisecond
			if seen.files {
				quiet *= 2
			}
			if seen != sent && seen.items > 0 && time.Since(since) >= quiet {
				sent, c.signalled = seen, last
				select {
				case changes <- struct{}{}:
				default:
				}
			}
			delay = 100 * time.Millisecond
			if seen != sent && age < 500*time.Millisecond {
				delay = 15 * time.Millisecond
			}
			return nil
		}
		switch idle := idleSeconds(combinedSession, anyInput); {
		case idle <= 3:
			delay = 100 * time.Millisecond
		case idle <= 300:
			delay = time.Second
		default:
			delay = 3 * time.Second
		}
		return nil
	}
	if err := c.withPasteboard(poll); err != nil {
		return nil, err
	}
	go func() {
		defer close(changes)
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.done:
				return
			case <-timer.C:
				if c.withPasteboard(poll) != nil {
					return
				}
				timer.Reset(delay)
			}
		}
	}()
	return changes, nil
}

func (c *macClipboard) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	close(c.done)
	return nil
}

func nsString(s string) objc.ID {
	str := stringClass.Send(alloc)
	str = str.Send(initBytes, []byte(s), len(s), utf8Encoding)
	return str.Send(autorelease)
}

func goString(str objc.ID) string {
	n := objc.Send[uint](str, byteLength, utf8Encoding)
	p := objc.Send[*byte](str, utf8String)
	return string(unsafe.Slice(p, n))
}

func isSecret(pb objc.ID) bool {
	secret := func(item objc.ID) bool {
		t := item.Send(types)
		return objc.Send[bool](t, contains, concealed) || objc.Send[bool](t, contains, transient)
	}
	if secret(pb) {
		return true
	}
	items := pb.Send(pasteboardItems)
	for i := range objc.Send[uint](items, count) {
		if secret(items.Send(objectAtIndex, i)) {
			return true
		}
	}
	return false
}

func readPasteboard(pb objc.ID) (Content, error) {
	if isSecret(pb) {
		return Content{Secret: true}, nil
	}
	urls := pb.Send(readObjects, urlClasses, urlOptions)
	if n := objc.Send[uint](urls, count); n > 0 {
		paths := make([]string, n)
		for i := range paths {
			url := urls.Send(objectAtIndex, i)
			path := url.Send(filePathURL).Send(pathSelector)
			if path == 0 {
				return Content{}, errors.New("cannot resolve pasteboard file URL")
			}
			paths[i] = goString(path)
		}
		return Content{Kind: Files, Paths: paths}, nil
	}
	if str := pb.Send(stringForType, plainText); str != 0 {
		text := strings.ReplaceAll(goString(str), "\r\n", "\n")
		return Content{Kind: Text, Text: strings.ReplaceAll(text, "\r", "\n")}, nil
	}
	return Content{}, nil
}

func (c *macClipboard) Read(ctx context.Context) (content Content, err error) {
	err = c.withPasteboard(func(pb objc.ID) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		signalled := c.signalled
		c.signalled = -1
		if signalled != -1 && int(pb.Send(changeCount)) != signalled {
			return nil // The copy that was signalled is gone.
		}
		content, err = readPasteboard(pb)
		return err
	})
	return content, err
}

func (c *macClipboard) WriteText(text string) error {
	return c.withPasteboard(func(pb objc.ID) error {
		str := nsString(text)
		if str == 0 {
			return errors.New("invalid UTF-8 clipboard text")
		}
		// A later changeCount read could capture another application's copy.
		c.own = int(pb.Send(clearContents))
		if !objc.Send[bool](pb, setString, str, plainText) {
			return errors.New("cannot write pasteboard text")
		}
		return nil
	})
}

func (c *macClipboard) WriteFiles(paths []string) error {
	return c.withPasteboard(func(pb objc.ID) error {
		urls := arrayClass.Send(array)
		for _, path := range paths {
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			name := nsString(path)
			if name == 0 {
				return errors.New("invalid UTF-8 file path")
			}
			url := urlClass.Send(fileURL, name, info.IsDir())
			urls.Send(addObject, url)
		}
		c.own = int(pb.Send(clearContents))
		if !objc.Send[bool](pb, writeObjects, urls) {
			return errors.New("cannot write pasteboard files")
		}
		return nil
	})
}
