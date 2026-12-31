package autostart

import (
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
)

func launchAgent() (string, string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", "sclip.agent.plist"), fmt.Sprintf("gui/%d", os.Getuid()), err
}

func Install(exe string) error {
	path, domain, err := launchAgent()
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	cache = filepath.Join(cache, "sclip")
	if err := os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>sclip.agent</string>
<key>ProgramArguments</key><array><string>%s</string><string>agent</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, html.EscapeString(exe), html.EscapeString(filepath.Join(cache, "agent.log")))
	if err := os.WriteFile(path, []byte(plist), 0600); err != nil {
		return err
	}
	return exec.Command("launchctl", "bootstrap", domain, path).Run()
}

func Uninstall() error {
	path, domain, err := launchAgent()
	if err != nil {
		return err
	}
	if err := exec.Command("launchctl", "bootout", domain, path).Run(); err != nil {
		return err
	}
	return os.Remove(path)
}
