// Package notify shows popups. Each system has its own implementation of New() (Notifier, error).
package notify

type Notifier interface {
	// Show returns at once. A new popup replaces the previous one where the
	// system allows it. Failures are logged.
	Show(title, text string)
	Close() error
}
