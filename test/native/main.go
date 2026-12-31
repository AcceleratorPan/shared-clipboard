package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type check struct {
	ctx      context.Context
	exe, dir string
	agent    *exec.Cmd
	exited   chan struct{}
	peer
	pass, fail int
	skip       int
	popups     int
	detail     string
}

func main() {
	exe, err := os.Executable()
	if err != nil {
		fmt.Println("FAIL cannot locate sclip-check")
		os.Exit(1)
	}
	path := flag.String("sclip", filepath.Join(filepath.Dir(exe), program), "path to sclip")
	install := flag.Bool("install", false, "check installation at login")
	flag.Usage = func() { fmt.Fprintln(os.Stderr, "usage: sclip-check [-sclip PATH] [-install]") }
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	c := &check{ctx: ctx}
	c.exe, err = filepath.Abs(*path)
	if err != nil {
		c.failure("invalid sclip path")
	} else {
		c.run(*install)
	}
	if ctx.Err() != nil {
		c.failure("interrupted")
	}
	fmt.Printf("Please confirm you saw %d expected popups (some may replace earlier ones).\n", c.popups)
	fmt.Printf("%d PASS, %d FAIL, %d SKIP\n", c.pass, c.fail, c.skip)
	fmt.Println(runtime.GOOS, version(), runtime.GOARCH)
	stop()
	if c.fail > 0 {
		os.Exit(1)
	}
}

func (c *check) failure(reason string) {
	c.fail++
	fmt.Println("FAIL", reason)
}

func (c *check) run(install bool) {
	if _, err := c.command(c.ctx, "status"); err == nil {
		fmt.Println("Stop the running sclip agent first, then start this check again.")
		os.Exit(1)
	} else if _, ok := err.(*exec.ExitError); !ok {
		c.failure("cannot run sclip status")
		return
	}

	dir, err := os.MkdirTemp(tempBase, "sc-")
	if err != nil {
		c.failure("cannot create temporary home")
		return
	}
	c.dir = dir
	defer func() {
		if c.fail > 0 {
			cache, _ := os.UserCacheDir()
			log, _ := os.ReadFile(filepath.Join(cache, "sclip", "agent.log"))
			fmt.Printf("Log of the agent:\n%s", log)
		}
		if os.RemoveAll(dir) != nil {
			c.failure("could not remove temporary home")
		}
	}()
	for _, key := range homeVars {
		if os.Setenv(key, dir) != nil {
			c.failure("cannot isolate " + key)
			return
		}
	}

	fmt.Println("This check uses the clipboard for about a minute. Please avoid copying until it finishes.")
	start := time.Now()
	saved, err := c.clip(c.ctx, "read", "")
	if err != nil {
		c.failure(fmt.Sprintf("cannot save clipboard text with %s, gave up after %s", tool, time.Since(start).Round(time.Second)))
		return
	}
	defer func() {
		if _, err := c.clip(context.Background(), "restore", saved); err != nil {
			c.failure("could not restore clipboard text")
		}
	}()
	defer func() {
		if c.stopAgent() != nil {
			c.failure("could not stop the agent")
		}
		if c.shutdown() != nil {
			c.failure("could not stop the server")
		}
	}()

	ready := false
	for i, step := range c.steps() {
		if c.ctx.Err() != nil {
			return
		}
		name := fmt.Sprintf("%2d %s", i+1, step.name)
		var skip string
		switch {
		case i+1 == 17 && !install:
			skip = "changes this computer's login items"
		case i+1 == 9 && runtime.GOOS == "linux":
			skip = "xclip cannot offer text and the secret target together"
		case i+1 == 10 && runtime.GOOS == "darwin":
			skip = "macOS has no cut marker"
		case i+1 > 2 && i+1 < 17 && !ready:
			skip = "pairing or connection failed"
		}
		if skip != "" {
			c.skip++
			fmt.Println("SKIP", name, "-", skip)
			continue
		}
		c.detail = ""
		err := step.run()
		if i+1 == 2 {
			ready = err == nil
		}
		if err != nil {
			c.failure(name + " - " + strings.ReplaceAll(err.Error(), "\n", ", "))
		} else {
			c.pass++
			fmt.Println("PASS", name+c.detail)
		}
	}
}

// Keep child output private. Status and system errors can contain identifiers.
func (c *check) command(ctx context.Context, args ...string) (string, error) {
	limit := 35 * time.Second
	if args[0] == "status" || args[0] == "agent" {
		limit = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.exe, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return string(out), err
}

func (c *check) cli(args ...string) error {
	if _, err := c.command(c.ctx, args...); err != nil {
		return errors.New("sclip " + args[0] + " failed")
	}
	return nil
}

func (c *check) startAgent(paused bool) error {
	cmd := exec.CommandContext(c.ctx, c.exe, "agent")
	if cmd.Start() != nil {
		return errors.New("agent failed to start")
	}
	c.agent = cmd
	done := make(chan struct{})
	c.exited = done
	go func() {
		cmd.Wait()
		close(done)
	}()
	return c.connected(paused)
}

func (c *check) stopAgent() error {
	if c.agent == nil {
		return nil
	}
	c.agent.Process.Kill()
	select {
	case <-c.exited:
		c.agent = nil
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("agent did not exit")
	}
}

func (c *check) connected(paused bool) error {
	return c.until("status did not show a connected agent with the expected pause state", func() bool {
		out, err := c.command(c.ctx, "status")
		return err == nil && strings.Contains(out, "Connected: true") &&
			strings.Contains(out, fmt.Sprintf("Paused: %t", paused))
	})
}

func (c *check) until(reason string, ok func() bool) error {
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-c.exited:
			return errors.New("agent exited")
		default:
		}
		if ok() {
			return nil
		}
		time.Sleep(80 * time.Millisecond)
	}
	return errors.New(reason)
}

func (c *check) idle() error {
	if err := c.stopAgent(); err != nil {
		return err
	}
	if err := c.startAgent(false); err != nil {
		return err
	}
	cmd := c.agent
	select {
	case <-c.ctx.Done():
		return c.ctx.Err()
	case <-c.exited:
		return errors.New("agent exited early")
	case <-time.After(20 * time.Second):
	}
	if err := c.stopAgent(); err != nil {
		return err
	}
	ps := cmd.ProcessState
	c.detail = fmt.Sprintf(" (CPU %s)", ps.UserTime()+ps.SystemTime())
	return nil
}

func (c *check) login() error {
	// Finish uninstall even if interrupted during install.
	ctx := context.Background()
	if _, err := c.command(ctx, "install"); err != nil {
		return errors.New("sclip install failed")
	}
	found := registered(c, true)
	if _, err := c.command(ctx, "uninstall"); err != nil {
		return errors.New("sclip uninstall failed")
	}
	if !registered(c, false) || !found {
		return errors.New("incorrect login entry or entry remains after uninstall")
	}
	return nil
}
