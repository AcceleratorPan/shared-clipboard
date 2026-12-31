package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"sclip/internal/clipboard"
	"sclip/internal/notify"
)

func selftest(ctx context.Context) error {
	passed := true
	check := func(step string, ok bool) {
		if ok {
			fmt.Println("PASS", step)
		} else {
			fmt.Println("FAIL", step)
			passed = false
		}
	}
	writer, err := clipboard.New()
	if err != nil {
		return err
	}
	defer writer.Close()
	reader, err := clipboard.New()
	if err != nil {
		return err
	}
	defer reader.Close()
	prev, err := reader.Read(ctx)
	if err != nil {
		return err
	}
	own, err := writer.Watch(ctx)
	if err != nil {
		return err
	}
	changes, err := reader.Watch(ctx)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "sclip-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	paths := []string{filepath.Join(dir, "file"), filepath.Join(dir, "folder")}
	if err := os.WriteFile(paths[0], []byte("sclip"), 0600); err != nil {
		return err
	}
	if err := os.Mkdir(paths[1], 0700); err != nil {
		return err
	}
	verify := func(name string, err error, want clipboard.Content) {
		check(name+" write", err == nil)
		select {
		case <-changes:
			check(name+" signal", true)
		case <-time.After(5 * time.Second):
			check(name+" signal", false)
		}
		got, err := reader.Read(ctx)
		check(name+" read", err == nil && got.Kind == want.Kind && got.Text == want.Text && slices.Equal(got.Paths, want.Paths))
		// The reader can signal the same copy more than once.
		until := time.After(time.Second)
		for {
			select {
			case <-changes:
			case <-own:
				check(name+" writer silent", false)
				return
			case <-until:
				check(name+" writer silent", true)
				return
			}
		}
	}
	const text = "Hello 世界\nПривіт 🐈\nمرحبا"
	verify("text", writer.WriteText(text), clipboard.Content{Kind: clipboard.Text, Text: text})
	verify("files", writer.WriteFiles(paths), clipboard.Content{Kind: clipboard.Files, Paths: paths})
	if prev.Kind == clipboard.Text {
		check("restore text", writer.WriteText(prev.Text) == nil)
	}
	pop, err := notify.New()
	check("popup", err == nil)
	if err == nil {
		pop.Show("Shared clipboard", "Self-test notification.")
		fmt.Println("A popup should be visible now.")
		time.Sleep(5 * time.Second)
		pop.Close()
	}
	if !passed {
		return errors.New("selftest failed")
	}
	return nil
}
