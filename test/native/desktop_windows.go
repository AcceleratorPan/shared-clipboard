package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	program     = "sclip.exe"
	tempBase    = ""
	tool        = "powershell.exe"
	observation = time.Second
	runKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
)

var homeVars = []string{"AppData", "LocalAppData", "TEMP", "TMP"}

func version() string {
	v := windows.RtlGetVersion()
	return fmt.Sprintf("%d.%d.%d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
}

const powershell = `
$ErrorActionPreference = 'Stop'
$utf8 = [Text.UTF8Encoding]::new($false)
[Console]::InputEncoding = $utf8
[Console]::OutputEncoding = $utf8
$OutputEncoding = $utf8
Add-Type -AssemblyName System.Windows.Forms
$file = [IO.Path]::Combine($env:TEMP, 'clipboard.txt')
$op = $env:SCLIP_ACTION
if ($op -eq 'read' -or $op -eq 'paths') {
    if ($op -eq 'read') {
        $value = [System.Windows.Forms.Clipboard]::GetText([System.Windows.Forms.TextDataFormat]::UnicodeText)
    } else {
        $value = [string]([System.Windows.Forms.Clipboard]::GetFileDropList() -join [char]10)
    }
    [IO.File]::WriteAllText($file, $value, $utf8)
} else {
    $value = $utf8.GetString([IO.File]::ReadAllBytes($file))
    $data = [System.Windows.Forms.DataObject]::new()
    if ($op -eq 'files' -or $op -eq 'cut') {
        $paths = [System.Collections.Specialized.StringCollection]::new()
        [string[]]$names = $value.Split([char]10)
        $paths.AddRange($names)
        $data.SetFileDropList($paths)
        if ($op -eq 'cut') {
            $data.SetData('Preferred DropEffect', $false, [IO.MemoryStream]::new([byte[]](2,0,0,0)))
        }
    } elseif ($value.Length -eq 0) {
        [System.Windows.Forms.Clipboard]::Clear()
        exit 0
    } else {
        $data.SetText($value, [System.Windows.Forms.TextDataFormat]::UnicodeText)
        if ($op -eq 'secret') {
            $data.SetData('ExcludeClipboardContentFromMonitorProcessing', $false, [IO.MemoryStream]::new([byte[]](1,0,0,0)))
        }
    }
    [System.Windows.Forms.Clipboard]::SetDataObject($data, $true)
}
exit 0
`

func (c *check) clip(ctx context.Context, action, data string) (string, error) {
	ctx, stop := context.WithTimeout(ctx, time.Minute) // The first start of PowerShell can be slow.
	defer stop()
	path := filepath.Join(c.dir, "clipboard.txt")
	read := action == "read" || action == "paths"
	if !read {
		if action == "text" {
			data = strings.ReplaceAll(data, "\n", "\r\n")
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			return "", err
		}
	}
	cmd := exec.CommandContext(ctx, tool, "-NoProfile", "-STA", "-NonInteractive", "-Command", powershell)
	cmd.Env = append(os.Environ(), "SCLIP_ACTION="+action)
	if err := cmd.Run(); err != nil || !read {
		return "", err
	}
	b, err := os.ReadFile(path)
	return string(b), err
}

func (c *check) install() (err error) {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return errors.New("cannot open login key")
	}
	defer key.Close()
	old, typ, err := key.GetStringValue("sclip")
	if err == nil {
		defer func() {
			var restore error
			if typ == registry.EXPAND_SZ {
				restore = key.SetExpandStringValue("sclip", old)
			} else {
				restore = key.SetStringValue("sclip", old)
			}
			if restore != nil {
				err = errors.Join(err, errors.New("could not restore previous Run value"))
			}
		}()
	} else if err == registry.ErrNotExist {
		defer func() {
			if err != nil {
				if remove := key.DeleteValue("sclip"); remove != nil && remove != registry.ErrNotExist {
					err = errors.Join(err, errors.New("could not remove test Run value"))
				}
			}
		}()
	} else {
		return errors.New("cannot save previous Run value")
	}
	return c.login()
}

func registered(c *check, present bool) bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	got, typ, err := key.GetStringValue("sclip")
	if !present {
		return err == registry.ErrNotExist
	}
	want := `"` + filepath.Join(filepath.Dir(c.exe), "sclipw.exe") + `"`
	return err == nil && typ == registry.SZ && strings.EqualFold(got, want)
}
