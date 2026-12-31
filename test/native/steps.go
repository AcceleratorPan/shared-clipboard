package main

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"sclip/internal/bundle"
	"sclip/internal/proto"
)

type step struct {
	name string
	run  func() error
}

const sample = "   東京\nПривіт 🐈\nمرحبا\nΚαλημέρα   "

func (c *check) steps() []step {
	return []step{
		{"sclip selftest", func() error {
			out, err := c.command(c.ctx, "selftest")
			if strings.Contains(out, "PASS popup") {
				c.popups++
			}
			if err != nil {
				for line := range strings.SplitSeq(out, "\n") {
					if reason, failed := strings.CutPrefix(line, "FAIL "); failed {
						return errors.New("selftest failed at " + reason)
					}
				}
				return errors.New("selftest failed or timed out")
			}
			return nil
		}},
		{"pair, connect and status", func() error {
			c.addr = "127.0.0.1:0"
			if err := c.startServer(); err != nil {
				return err
			}
			return c.startAgent(false)
		}},
		{"text to peer", func() error { return c.sendText(sample, true) }},
		{"text from peer", func() error { return c.receiveText("  peer\n" + sample) }},
		{"3 MB text both ways", func() error {
			body := strings.Repeat("東京abcd", 300_000)
			return errors.Join(c.sendText(body, false), c.receiveText("副本"+body[6:]))
		}},
		{"file and folder to peer", func() error { return c.sendFiles(tree(), false) }},
		{"file and folder from peer, including name rules", c.receiveTree},
		{"10 MB streamed before commit both ways", func() error {
			return errors.Join(c.sendFiles(binaryFile("out.bin", 10), false), c.receiveStream())
		}},
		{"secret text ignored", func() error { return c.ignored("secret", "concealed sample") }},
		{"cut file ignored", func() error {
			paths, err := c.create([]entry{{Path: "cut.txt", Data: []byte("cut")}})
			if err != nil {
				return err
			}
			return c.ignored("cut", paths[0])
		}},
		{"one commit for two copies, no text or file echo", c.echo},
		{"pause both ways, restart paused, resume", c.pause},
		{"25 MB manual send and get files", c.manual},
		{"automatic reconnect on the same port", c.reconnect},
		{"second agent refused", func() error {
			out, err := c.command(c.ctx, "agent")
			if err == nil || !strings.Contains(out, "already running") {
				return errors.New("expected an already running error")
			}
			return nil
		}},
		{"20 s idle", c.idle},
		{"install and uninstall", c.install},
	}
}

func (c *check) copy(kind, value string) error {
	if _, err := c.clip(c.ctx, kind, value); err != nil {
		return errors.New(tool + " could not copy " + kind)
	}
	return nil
}

func (c *check) sendText(value string, timed bool) error {
	start := time.Now()
	if err := c.copy("text", value); err != nil {
		return err
	}
	copied := time.Now()
	f, err := c.wait("local text", func(f frame) bool {
		return f.Channel == proto.Text && !f.at.Before(start)
	})
	if err != nil {
		return err
	}
	c.popups++
	if timed {
		c.detail = fmt.Sprintf(" (arrival minus tool return %s)", f.at.Sub(copied).Round(time.Microsecond))
	}
	got, err := bundle.DecodeText(f.data, proto.MaxText)
	if err != nil || got != value {
		return errors.New("peer text differs")
	}
	return nil
}

func (c *check) receiveText(value string) error {
	if err := c.put(nil, bundle.EncodeText(value)); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		value = strings.ReplaceAll(value, "\n", "\r\n")
	}
	return c.until("pasted text differs or could not be read", func() bool {
		got, err := c.clip(c.ctx, "read", "")
		return err == nil && got == value
	})
}

func (c *check) quiet(want int64) error {
	select {
	case <-c.ctx.Done():
		return c.ctx.Err()
	case <-c.exited:
		return errors.New("agent exited")
	case <-time.After(observation):
	}
	if got := c.commits.Load(); got != want {
		return fmt.Errorf("expected %d total commits, got %d", want, got)
	}
	return nil
}

func (c *check) ignored(kind, value string) error {
	before := c.commits.Load()
	if err := c.copy(kind, value); err != nil {
		return err
	}
	if err := c.quiet(before); err != nil {
		return err
	}
	return c.connected(false)
}

func (c *check) echo() error {
	before := c.commits.Load()
	if err := c.sendText("same twice", false); err != nil {
		return err
	}
	if err := c.copy("text", "same twice"); err != nil {
		return err
	}
	duplicate := c.quiet(before + 1)
	before = c.commits.Load()
	if err := c.receiveText("no text echo"); err != nil {
		return errors.Join(duplicate, err)
	}
	text := c.quiet(before + 1)
	before = c.commits.Load()
	files := []entry{{Path: "echo.txt", Data: []byte("no file echo")}}
	meta, data := encode(files)
	if err := c.put(meta, data); err != nil {
		return errors.Join(duplicate, text, err)
	}
	if err := c.pasted(files); err != nil {
		return errors.Join(duplicate, text, err)
	}
	return errors.Join(duplicate, text, c.quiet(before+1))
}

func (c *check) pause() (err error) {
	if err := c.cli("pause"); err != nil {
		return err
	}
	defer func() {
		if resume := c.cli("resume"); resume != nil {
			err = errors.Join(err, resume)
		} else if err == nil {
			err = c.sendText("resumed", false)
		}
	}()
	if err := c.connected(true); err != nil {
		return err
	}
	if err := c.stopAgent(); err != nil {
		return err
	}
	if err := c.startAgent(true); err != nil {
		return err
	}
	before := c.commits.Load()
	if err := c.copy("text", "paused here"); err != nil {
		return err
	}
	if err := c.quiet(before); err != nil {
		return err
	}
	if err := c.put(nil, bundle.EncodeText("paused there")); err != nil {
		return err
	}
	if err := c.quiet(before + 1); err != nil {
		return err
	}
	got, err := c.clip(c.ctx, "read", "")
	if err != nil || got != "paused here" {
		return errors.New("clipboard changed while paused")
	}
	return c.connected(true)
}

func (c *check) reconnect() error {
	if err := c.shutdown(); err != nil {
		return err
	}
	if err := c.until("agent did not disconnect", func() bool {
		out, err := c.command(c.ctx, "status")
		return err == nil && strings.Contains(out, "Connected: false")
	}); err != nil {
		return err
	}
	if err := c.startServer(); err != nil {
		return err
	}
	if err := c.connected(false); err != nil {
		return err
	}
	return errors.Join(c.sendText("reconnected here", false), c.receiveText("reconnected there"))
}

func (c *check) manual() error {
	files := binaryFile("manual.bin", 25)
	if err := c.sendFiles(files, true); err != nil {
		return err
	}
	if err := c.cli("get", "files"); err != nil {
		return err
	}
	return c.pasted(files)
}
