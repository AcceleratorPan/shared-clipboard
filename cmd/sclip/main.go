package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"sclip/internal/agent"
	"sclip/internal/autostart"
	"sclip/internal/clipboard"
	"sclip/internal/notify"
)

const usage = `usage: sclip pair HOST:PORT CODE NAME
       sclip agent | send | get text|files | pause | resume | status
       sclip install | uninstall | selftest | version`

var release = "unreleased" // Set by scripts/build.sh.

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 4 && args[0] == "pair" {
		return agent.Pair(ctx, args[1], args[2], args[3])
	}
	if len(args) != 1 && !(len(args) == 2 && args[0] == "get") {
		return errors.New(usage)
	}
	action := strings.Join(args, " ")
	switch action {
	case "agent":
		info, err := os.Stderr.Stat()
		null, _ := os.Stat(os.DevNull)
		background := err != nil || info.Mode()&os.ModeCharDevice == 0 || os.SameFile(info, null)
		return agent.Run(ctx, clipboard.New, notify.New, background)
	case "install":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		return autostart.Install(exe)
	case "uninstall":
		return autostart.Uninstall()
	case "selftest":
		return selftest(ctx)
	case "version":
		fmt.Println(release)
		return nil
	case "send", "get text", "get files", "pause", "resume", "status":
		out, err := agent.Command(action)
		if err == nil {
			fmt.Println(out)
		}
		return err
	default:
		return errors.New(usage)
	}
}
