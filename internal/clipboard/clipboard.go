// Package clipboard reads, writes and watches the system clipboard.
// Each system has its own implementation of New() (Clipboard, error).
package clipboard

import "context"

type Kind int

const (
	None Kind = iota // empty, or neither text nor files
	Text
	Files
)

type Content struct {
	Kind   Kind
	Text   string   // LF line endings
	Paths  []string // absolute
	Secret bool     // marked by a password manager
	Cut    bool     // files that were cut, not copied
}

type Clipboard interface {
	// Watch signals changes that were not made through this Clipboard. A second
	// Clipboard in the same process counts as another program. The channel has
	// a buffer of one; signals that arrive while one is waiting are merged.
	Watch(ctx context.Context) (<-chan struct{}, error)
	Read(ctx context.Context) (Content, error)
	WriteText(text string) error
	WriteFiles(paths []string) error
	Close() error
}
