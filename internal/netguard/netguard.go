// Package netguard stops Relay from connecting to internal addresses, since
// customers choose the URLs it sends to.
package netguard

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"syscall"
)

var ErrBlocked = errors.New("the address is private or reserved")

// Every IPv4 range that is not ordinary public internet.
// https://www.iana.org/assignments/iana-ipv4-special-registry
var blockedV4 = prefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
)

// IPv6 works the other way round: only the public range is open, less the parts
// that are reserved or that wrap an IPv4 address.
var (
	publicV6  = netip.MustParsePrefix("2000::/3")
	blockedV6 = prefixes("2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20")
)

// Guard blocks every non-public address except those in its exceptions. The
// zero Guard has none.
type Guard struct {
	exceptions []netip.Prefix
}

// New reads a comma-separated list of address ranges to allow, such as
// "127.0.0.0/8". It is meant for mock endpoints in tests and demos.
func New(exceptions string) (Guard, error) {
	var g Guard
	if exceptions == "" {
		return g, nil
	}
	for _, text := range strings.Split(exceptions, ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(text))
		if err != nil {
			return Guard{}, fmt.Errorf("address range %q: %w", text, err)
		}
		// A range that isn't written exactly probably allows more, or less, than
		// its author meant.
		if p != p.Masked() || p.Addr().Is4In6() {
			return Guard{}, fmt.Errorf("address range %q: write it as its first address, such as 10.0.0.0/8", text)
		}
		g.exceptions = append(g.exceptions, p)
	}
	return g, nil
}

func (g Guard) HasExceptions() bool { return len(g.exceptions) > 0 }

func (g Guard) Allows(addr netip.Addr) bool {
	// ::ffff:10.0.0.1 reaches 10.0.0.1, and a zone never matches a prefix.
	addr = addr.Unmap().WithZone("")
	if in(addr, g.exceptions) {
		return true
	}
	if addr.Is4() {
		return !in(addr, blockedV4)
	}
	return publicV6.Contains(addr) && !in(addr, blockedV6)
}

// Control is for net.Dialer. It runs after the name is resolved and right
// before connecting, so a name that changes its answer cannot get past it.
func (g Guard) Control(_, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil || !g.Allows(target.Addr()) {
		return ErrBlocked
	}
	return nil
}

func in(addr netip.Addr, list []netip.Prefix) bool {
	for _, p := range list {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, text := range list {
		out[i] = netip.MustParsePrefix(text)
	}
	return out
}
