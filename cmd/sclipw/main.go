//go:build windows

package main

import (
	"context"
	"os"

	"sclip/internal/agent"
	"sclip/internal/clipboard"
	"sclip/internal/notify"
)

func main() {
	if agent.Run(context.Background(), clipboard.New, notify.New, true) != nil {
		os.Exit(1)
	}
}
