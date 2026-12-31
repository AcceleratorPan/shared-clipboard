// Package netwatch signals local address changes and wake from sleep.
package netwatch

import (
	"net"
	"slices"
	"strings"
)

// addresses remembers the addresses that can lead to other computers. Systems
// also report addresses that a router only renewed.
type addresses struct{ known string }

func newAddresses() *addresses {
	a := new(addresses)
	a.changed()
	return a
}

func (a *addresses) changed() bool {
	list, _ := net.InterfaceAddrs()
	var now []string
	for _, addr := range list {
		if n, ok := addr.(*net.IPNet); ok && n.IP.IsGlobalUnicast() {
			now = append(now, n.String())
		}
	}
	slices.Sort(now)
	old := a.known
	a.known = strings.Join(now, " ")
	return a.known != old
}
