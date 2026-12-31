package autostart

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func desktopFile() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "autostart", "sclip.desktop"), nil
}

func Install(exe string) error {
	path, err := desktopFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	quoted := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "$", `\\$`, "\x60", "\\\\\x60", "%", "%%").Replace(exe)
	return os.WriteFile(path, []byte("[Desktop Entry]\nType=Application\nName=sclip\nExec=\""+quoted+"\" agent\nTerminal=false\n"), 0600)
}

func Uninstall() error {
	path, err := desktopFile()
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
