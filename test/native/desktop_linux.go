package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	program     = "sclip"
	tempBase    = "/tmp"
	tool        = "xclip"
	observation = time.Second
)

var homeVars = []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "TMPDIR"}

func version() string {
	var u unix.Utsname
	unix.Uname(&u)
	return unix.ByteSliceToString(u.Release[:])
}

func (c *check) clip(ctx context.Context, action, data string) (string, error) {
	ctx, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	target := "UTF8_STRING"
	if action == "files" || action == "paths" || action == "cut" {
		target = "x-special/gnome-copied-files"
	}
	args := []string{"-selection", "clipboard", "-target", target}
	if action == "read" || action == "paths" {
		cmd := exec.CommandContext(ctx, tool, append(args, "-o")...)
		out, err := cmd.Output()
		if e, ok := err.(*exec.ExitError); ok && strings.Contains(string(e.Stderr), "not available") {
			return "", nil
		}
		if err != nil || action == "read" {
			return string(out), err
		}
		mode, list, _ := strings.Cut(string(out), "\n")
		if mode != "copy" {
			return "", errors.New("expected copy")
		}
		var paths []string
		for line := range strings.SplitSeq(strings.TrimSuffix(list, "\n"), "\n") {
			u, err := url.Parse(line)
			if err != nil || u.Scheme != "file" {
				return "", errors.New("invalid file URL")
			}
			paths = append(paths, u.Path)
		}
		return strings.Join(paths, "\n"), nil
	}
	if action == "files" || action == "cut" {
		mode := "copy"
		if action == "cut" {
			mode = "cut"
		}
		paths := strings.Split(data, "\n")
		for i, p := range paths {
			paths[i] = (&url.URL{Scheme: "file", Path: p}).String()
		}
		data = mode + "\n" + strings.Join(paths, "\n")
	}
	// xclip forks the selection owner. Don't give it output pipes to keep open.
	cmd := exec.CommandContext(ctx, tool, append(args, "-i")...)
	cmd.Stdin = strings.NewReader(data)
	return "", cmd.Run()
}

func (c *check) install() error { return c.login() }

func registered(c *check, present bool) bool {
	path := filepath.Join(c.dir, "autostart", "sclip.desktop")
	data, err := os.ReadFile(path)
	if !present {
		return os.IsNotExist(err)
	}
	exe, err := filepath.EvalSymlinks(c.exe)
	quote := strings.NewReplacer("\\", "\\\\\\\\", "\"", "\\\\\"", "$", "\\\\$", "\x60", "\\\\\x60", "%", "%%")
	return err == nil && strings.Contains(string(data), "\nExec=\""+quote.Replace(exe)+"\" agent\n")
}
