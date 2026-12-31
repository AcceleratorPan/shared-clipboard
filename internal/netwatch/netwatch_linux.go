package netwatch

import (
	"context"
	"os"
	"sync"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// Watch merges pending changes and closes the channel when both listeners stop.
func Watch(ctx context.Context) <-chan struct{} {
	changes := make(chan struct{}, 1)
	signal := func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}

	var readers sync.WaitGroup
	socket := addressSocket()
	if socket != nil {
		readers.Go(func() {
			known := newAddresses()
			var buf [8192]byte
			for {
				if _, err := socket.Read(buf[:]); err != nil {
					return
				}
				if known.changed() {
					signal()
				}
			}
		})
	}
	readers.Go(func() { watchWake(ctx, signal) })
	go func() {
		<-ctx.Done()
		if socket != nil {
			socket.Close()
		}
		readers.Wait()
		close(changes)
	}()
	return changes
}

func addressSocket() *os.File {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return nil
	}
	addr := &unix.SockaddrNetlink{
		Family: unix.AF_NETLINK,
		Groups: unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_IPV6_IFADDR,
	}
	if unix.Bind(fd, addr) != nil {
		unix.Close(fd)
		return nil
	}
	return os.NewFile(uintptr(fd), "netlink-route")
}

func watchWake(ctx context.Context, signal func()) {
	const manager = "org.freedesktop.login1.Manager"
	bus, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return
	}
	defer bus.Close()
	events := make(chan *dbus.Signal, 1)
	bus.Signal(events)
	if bus.AddMatchSignalContext(ctx, dbus.WithMatchSender("org.freedesktop.login1"),
		dbus.WithMatchInterface(manager), dbus.WithMatchMember("PrepareForSleep")) != nil {
		return
	}
	for event := range events {
		if event.Name == manager+".PrepareForSleep" && len(event.Body) == 1 && event.Body[0] == false {
			signal()
		}
	}
}
