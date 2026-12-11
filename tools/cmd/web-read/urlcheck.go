// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
)

// The URL checks (D50): a URL is parsed once, here, and only the normalized
// form leaves this file. Two layers, so neither has to be perfect:
//
//  1. checkURL refuses anything but a plain https URL to a public DNS name:
//     no user info, no port but 443, no IP literal in any spelling, no
//     single-label or internal names, ASCII only (international names in
//     their xn-- form, which is what Jase sees when he approves one).
//  2. checkDial refuses a connection to any address that isn't public
//     unicast, on the address actually dialled, after DNS. That is what
//     stops a public name that resolves to a private address (DNS
//     rebinding, a wildcard DNS service), whatever checkURL let through.
//
// The pod's egress policy refuses private ranges too (24-web-read.yaml).

const maxURLLen = 2000

var (
	labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// A top-level label is letters, or an international one in xn-- form:
	// never all digits or hex, so no IPv4 spelling (127.1, 2130706433,
	// 0x7f.1) passes as a name.
	tldRe = regexp.MustCompile(`^([a-z]{2,63}|xn--[a-z0-9-]{1,59})$`)
)

// Names that are never on the internet, whatever DNS says.
var internalSuffixes = []string{"localhost", "local", "internal", "intranet", "lan", "home", "corp",
	"home.arpa", "arpa", "cluster.local", "svc", "invalid", "test", "onion", "localdomain"}

// errRefused marks a URL refused by the checks (as opposed to one that
// failed to load); its message is safe to show the model.
type errRefused struct{ why string }

func (e *errRefused) Error() string { return e.why }

func refused(format string, a ...any) error { return &errRefused{why: fmt.Sprintf(format, a...)} }

// checkURL parses raw and returns its normalized form, or why it's refused.
// blocked lists the site's own domains (and their subdomains), refused too.
func checkURL(raw string, blocked []string) (*url.URL, error) {
	if len(raw) > maxURLLen {
		return nil, refused("the URL is longer than %d bytes", maxURLLen)
	}
	for _, r := range raw {
		switch {
		case r <= 0x20 || r == 0x7f:
			return nil, refused("the URL has spaces or control characters; percent-encode them")
		case r == '\\':
			return nil, refused("the URL has a backslash")
		case r > 0x7e:
			return nil, refused("the URL has non-ASCII characters; use the xn-- form of an international name and percent-encode the path")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, refused("the URL doesn't parse")
	}
	switch {
	case u.Scheme != "https":
		return nil, refused("only https URLs can be read")
	case u.Opaque != "":
		return nil, refused("the URL has no host part (https://host/path)")
	case u.User != nil:
		return nil, refused("the URL has a user name or password in it")
	case u.Port() != "" && u.Port() != "443":
		return nil, refused("only the standard https port (443) can be read")
	}
	host, err := checkHost(u.Hostname(), blocked)
	if err != nil {
		return nil, err
	}
	n := &url.URL{Scheme: "https", Host: host, Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery}
	if n.Path == "" {
		n.Path = "/"
	}
	return n, nil
}

// checkHost returns the normalized host (lower case, no trailing dot), or
// why it's refused.
func checkHost(h string, blocked []string) (string, error) {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "" {
		return "", refused("the URL has no host")
	}
	if strings.ContainsAny(h, ":[]%") || net.ParseIP(h) != nil {
		return "", refused("an address can't be read, only a DNS name")
	}
	if len(h) > 253 {
		return "", refused("the host name is too long")
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return "", refused("a single-label name (%s) isn't on the internet", h)
	}
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return "", refused("%q isn't a valid DNS name", h)
		}
	}
	if !tldRe.MatchString(labels[len(labels)-1]) {
		return "", refused("%q isn't a public DNS name (an address, or an unknown kind of name)", h)
	}
	for _, s := range internalSuffixes {
		if h == s || strings.HasSuffix(h, "."+s) {
			return "", refused("%s is an internal name", h)
		}
	}
	for _, s := range blocked {
		if h == s || strings.HasSuffix(h, "."+s) {
			return "", refused("%s is one of the site's own domains, which research doesn't read", h)
		}
	}
	return h, nil
}

// Address ranges never dialled, beyond what netip's predicates cover.
var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"64:ff9b::/96", "64:ff9b:1::/48", // NAT64: could reach any IPv4, private included
		"2001::/32",     // Teredo
		"2002::/16",     // 6to4
		"2001:db8::/32", // documentation
		"100::/64",      // discard
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// publicAddr reports whether ip is a public unicast address.
func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

var errBlockedAddress = errors.New("blocked address")

// checkDial is the dialer's Control hook: it runs on the address about to
// be connected to, after DNS, for every connection (redirects included).
func checkDial(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", errBlockedAddress, address)
	}
	if ap.Port() != 443 || !publicAddr(ap.Addr()) {
		return fmt.Errorf("%w: %s", errBlockedAddress, address)
	}
	return nil
}
