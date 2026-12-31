package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"

	"sclip/internal/client"
	"sclip/internal/clipboard"
	"sclip/internal/netwatch"
	"sclip/internal/notify"
	"sclip/internal/proto"
	"sclip/internal/uptime"
)

type response struct {
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

type reply chan response

func (r reply) ok(s string) {
	if r != nil {
		r <- response{Output: s}
	}
}

func (r reply) fail(s string) {
	if r != nil {
		r <- response{Error: s}
	}
}

type command struct {
	action string
	reply  reply
}

func (a *agent) control(cmd command) {
	r := cmd.reply
	switch cmd.action {
	case "send":
		a.local(r)
	case "get text", "get files":
		a.get(proto.Channel(cmd.action[4:]), r)
	case "pause":
		a.Paused = true
		if a.down != nil && a.down.reply == nil {
			a.cancelDownload()
		}
		a.sendPause()
		a.save()
		r.ok("Paused")
	case "resume":
		a.Paused = false
		a.Handled = max(a.Handled, a.latest())
		if !a.fresh {
			a.offlineChange = true
		}
		a.sendPause()
		a.save()
		r.ok("Resumed")
	case "status":
		r.ok(a.status())
	default:
		r.fail("Unknown command.")
	}
}

func configDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "sclip"), nil
}

func saveJSON(path string, v any) error {
	f, err := os.CreateTemp(filepath.Dir(path), "*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := errors.Join(json.NewEncoder(f).Encode(v), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func loadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func Pair(ctx context.Context, addr, code, name string) error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	cfg, err := client.Pair(ctx, addr, code, name)
	if err != nil {
		return err
	}
	if err := saveJSON(filepath.Join(dir, "config.json"), cfg); err != nil {
		return err
	}
	conn, err := net.Dial("unix", filepath.Join(dir, "agent.sock"))
	if err == nil {
		_, err = exchange(conn, "paired")
		return err
	}
	path := filepath.Join(dir, "state.json")
	var st state
	if err := loadJSON(path, &st); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	st.Handled = 0
	return saveJSON(path, st)
}

func Command(action string) (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	conn, err := net.Dial("unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		return "", errors.New("agent is not running")
	}
	return exchange(conn, action)
}

func exchange(conn net.Conn, action string) (string, error) {
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(action); err != nil {
		return "", err
	}
	var res response
	if err := json.NewDecoder(conn).Decode(&res); err != nil {
		return "", err
	}
	if res.Error != "" {
		return "", errors.New(res.Error)
	}
	return res.Output, nil
}

func serve(conn net.Conn, commands chan<- command) {
	defer conn.Close()
	var action string
	if json.NewDecoder(conn).Decode(&action) != nil {
		return
	}
	cmd := command{action, make(reply, 1)}
	commands <- cmd
	json.NewEncoder(conn).Encode(<-cmd.reply)
}

func Run(ctx context.Context, open func() (clipboard.Clipboard, error), notifier func() (notify.Notifier, error), background bool) (err error) {
	dir, err := configDir()
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	cache = filepath.Join(cache, "sclip")
	for _, d := range []string{dir, filepath.Join(cache, "incoming"), filepath.Join(cache, "outgoing")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return err
		}
	}
	path := filepath.Join(dir, "agent.sock")
	if conn, err := net.Dial("unix", path); err == nil {
		conn.Close()
		return errors.New("agent is already running")
	}
	if background {
		f, openErr := os.OpenFile(filepath.Join(cache, "agent.log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if openErr != nil {
			return errors.New("cannot open agent log")
		}
		defer f.Close()
		log.SetOutput(f)
		defer func() {
			if err != nil {
				log.Print(err)
			}
		}()
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer ln.Close()
	cb, err := open()
	if err != nil {
		return err
	}
	defer cb.Close()
	pop, err := notifier()
	if err != nil {
		log.Print("notifications unavailable")
	} else {
		defer pop.Close()
	}
	commands := make(chan command)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn, commands)
		}
	}()
	network := netwatch.Watch(ctx)
	for ctx.Err() == nil {
		a := &agent{
			cb: cb, pop: pop, cache: cache, statePath: filepath.Join(dir, "state.json"),
			now: uptime.Now, slept: uptime.Slept, network: network,
		}
		if err := loadJSON(filepath.Join(dir, "config.json"), &a.cfg); err != nil {
			return errors.New("cannot load pairing, run sclip pair")
		}
		if err := loadJSON(a.statePath, &a.state); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("cannot load agent state")
		}
		a.server = client.New(a.cfg)
		if err := a.run(ctx, commands); err != nil {
			return err
		}
	}
	return nil
}
