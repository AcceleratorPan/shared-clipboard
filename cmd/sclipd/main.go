package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"sclip/internal/proto"
	"sclip/internal/server"
)

var release = "unreleased" // Set by scripts/build.sh.

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	usage := errors.New("usage: sclipd serve|pair|devices|revoke|version [flags] [ID]")
	if len(os.Args) < 2 {
		return usage
	}
	cmd := os.Args[1]
	if cmd == "version" {
		fmt.Println(release)
		return nil
	}
	flags := flag.NewFlagSet(cmd, flag.ExitOnError)
	dir := flags.String("data", "/var/lib/sclipd", "data directory")
	if cmd == "serve" {
		verbose := flags.Bool("v", false, "log requests and commits")
		addr := flags.String("addr", ":8377", "listen address")
		expire := flags.Duration("expire", 24*time.Hour, "item lifetime")
		flags.Parse(os.Args[2:])
		if flags.NArg() != 0 {
			return usage
		}
		s, err := server.New(server.Config{
			Dir: *dir, Expire: *expire, Log: slog.Default(), Verbose: *verbose,
			Limits: server.Limits{FilesBudget: proto.FilesBudget, MaxFiles: proto.MaxFiles},
		})
		if err != nil {
			return err
		}
		lc := net.ListenConfig{KeepAliveConfig: net.KeepAliveConfig{
			Enable: true, Idle: 10 * time.Minute, Interval: time.Minute, Count: 3,
		}}
		l, err := lc.Listen(context.Background(), "tcp", *addr)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return s.Serve(ctx, l)
	}
	flags.Parse(os.Args[2:])
	switch cmd {
	case "pair", "devices":
		if flags.NArg() != 0 {
			return usage
		}
	case "revoke":
		if flags.NArg() != 1 {
			return usage
		}
	default:
		return usage
	}
	info, err := os.Stat(*dir)
	if err != nil && !(cmd == "pair" && os.IsNotExist(err)) {
		return err
	}
	if info != nil {
		uid := int(info.Sys().(*syscall.Stat_t).Uid)
		if uid != os.Geteuid() {
			owner, err := user.LookupId(strconv.Itoa(uid))
			if err != nil {
				return err
			}
			return fmt.Errorf("run as the data directory owner: sudo -u %s sclipd %s", owner.Username, strings.Join(os.Args[1:], " "))
		}
	}
	switch cmd {
	case "pair":
		code, err := server.NewPairingCode(*dir)
		if err != nil {
			return err
		}
		fmt.Printf("%s\nsclip pair HOST:8377 %s <device name>\n", code, code)
	case "devices":
		list, err := server.Devices(*dir)
		if err != nil {
			return err
		}
		for _, d := range list {
			fmt.Printf("%s\t%s\t%s\n", d.ID, d.Name, d.PairedAt.Format(time.RFC3339))
		}
	case "revoke":
		return server.Revoke(*dir, flags.Arg(0))
	}
	return nil
}
