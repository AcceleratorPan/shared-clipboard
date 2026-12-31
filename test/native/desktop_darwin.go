package main

import (
	"context"
	"errors"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	program     = "sclip"
	tempBase    = "/private/tmp"
	tool        = "osascript"
	observation = 3500 * time.Millisecond // The idle agent polls every three seconds.
)

var homeVars = []string{"HOME", "TMPDIR"}

func version() string {
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	out, _ := exec.CommandContext(ctx, "/usr/bin/sw_vers", "-productVersion").Output()
	return strings.TrimSpace(string(out))
}

const jxa = `
ObjC.import('AppKit')
function run(argv) {
    const op = argv[0], file = argv[1]
    const pb = $.NSPasteboard.generalPasteboard
    const text = 'public.utf8-plain-text'
    const utf8 = $.NSUTF8StringEncoding
    if (op === 'read' || op === 'paths') {
        let result
        if (op === 'read') {
            const value = pb.stringForType(text)
            result = value.isNil() ? '' : ObjC.unwrap(value)
        } else {
            const items = pb.pasteboardItems
            if (items.isNil()) throw Error('Cannot read pasteboard items')
            const paths = []
            const count = items.count
            for (let i = 0; i < count; ++i) {
                const url = items.objectAtIndex(i).stringForType('public.file-url')
                if (!url.isNil()) paths.push(ObjC.unwrap($.NSURL.URLWithString(url).filePathURL.path))
            }
            result = paths.join('\n')
        }
        if (!$(result).dataUsingEncoding(utf8).writeToFileAtomically(file, true))
            throw Error('Cannot save pasteboard result')
        return
    }
    const value = $.NSString.alloc.initWithDataEncoding($.NSData.dataWithContentsOfFile(file), utf8)
    const objects = $.NSMutableArray.array
    if (op === 'files') {
        ObjC.unwrap(value).split('\n').forEach(function(path) {
            objects.addObject($.NSURL.fileURLWithPath(path))
        })
    } else {
        const item = $.NSPasteboardItem.alloc.init
        if (!item.setStringForType(value, text)) throw Error('Cannot set text')
        if (op === 'secret' && !item.setStringForType('1', 'org.nspasteboard.ConcealedType'))
            throw Error('Cannot set secret marker')
        objects.addObject(item)
    }
    pb.clearContents
    if (!pb.writeObjects(objects)) throw Error('Cannot write pasteboard')
    if (op === 'files') {
        // File items still on their way are lost if their program quits now.
        // Finder stays open too.
        const count = pb.changeCount
        $.NSFileHandle.fileHandleWithStandardOutput.writeData($('written').dataUsingEncoding(utf8))
        while (pb.changeCount === count) {
            delay(0.05)
            $.NSRunLoop.currentRunLoop.runUntilDate($.NSDate.date)
        }
    }
}
`

func (c *check) clip(ctx context.Context, action, data string) (string, error) {
	ctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	path := filepath.Join(c.dir, "clipboard.txt")
	read := action == "read" || action == "paths"
	if !read {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			return "", err
		}
	}
	if action == "files" {
		// It runs until the next copy.
		cmd := exec.CommandContext(c.ctx, tool, "-l", "JavaScript", "-e", jxa, action, path)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return "", err
		}
		if err := cmd.Start(); err != nil {
			return "", err
		}
		limit := time.AfterFunc(10*time.Second, func() { cmd.Process.Kill() })
		_, err = io.ReadFull(out, make([]byte, len("written")))
		limit.Stop()
		go cmd.Wait()
		return "", err
	}
	cmd := exec.CommandContext(ctx, tool, "-l", "JavaScript", "-e", jxa, action, path)
	if err := cmd.Run(); err != nil || !read {
		return "", err
	}
	b, err := os.ReadFile(path)
	return string(b), err
}

func (c *check) install() error {
	// launchd starts the job immediately and does not inherit the caller's HOME.
	const launchctl = `#!/bin/sh
set -e
if [ "$1" = bootstrap ]; then
    /usr/bin/plutil -insert EnvironmentVariables -json '{}' "$3"
    /usr/bin/plutil -insert EnvironmentVariables.HOME -string "$HOME" "$3"
fi
exec /bin/launchctl "$@"
`
	if os.WriteFile(filepath.Join(c.dir, "launchctl"), []byte(launchctl), 0700) != nil {
		return errors.New("cannot isolate LaunchAgent")
	}
	path := os.Getenv("PATH")
	if os.Setenv("PATH", c.dir) != nil {
		return errors.New("cannot set temporary launch path")
	}
	defer os.Setenv("PATH", path)
	return c.login()
}

func registered(c *check, present bool) bool {
	path := filepath.Join(c.dir, "Library", "LaunchAgents", "sclip.agent.plist")
	data, err := os.ReadFile(path)
	if !present {
		return os.IsNotExist(err)
	}
	exe, err := filepath.EvalSymlinks(c.exe)
	return err == nil && strings.Contains(string(data), "<string>"+html.EscapeString(exe)+"</string>") &&
		strings.Contains(string(data), "<string>agent</string>")
}
