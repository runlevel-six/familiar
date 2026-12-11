// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"net/netip"
	"testing"
)

// The classic bypasses (D50: "a test suite of the classic bypasses first").
// Every one of these must be refused by checkURL; the address layer has its
// own table below. A well-formed public name that resolves to a private
// address (127.0.0.1.nip.io and its kind, DNS rebinding) passes here by
// design: checkDial refuses it after DNS (TestFetchRefusesPrivateResolution).
func TestCheckURLRefusesBypasses(t *testing.T) {
	blocked := []string{"example-site.org"}
	for _, raw := range []string{
		// Schemes other than https.
		"http://docs.cilium.io/", "HTTP://docs.cilium.io/", "ftp://docs.cilium.io/", "file:///etc/passwd",
		"gopher://docs.cilium.io/", "javascript:alert(1)", "data:text/html,hi", "//docs.cilium.io/",
		"docs.cilium.io/path", "https:docs.cilium.io", "https:/docs.cilium.io/",
		// User info: the classic "looks like one host, is another".
		"https://docs.cilium.io@evil.example.net/", "https://user:pw@docs.cilium.io/", "https://@docs.cilium.io/", // gitleaks:allow (synthetic credential: the check must refuse it)
		"https://docs.cilium.io%40evil.example.net/",
		// Ports.
		"https://docs.cilium.io:8443/", "https://docs.cilium.io:80/", "https://docs.cilium.io:0443x/",
		// IPv4 in every spelling.
		"https://127.0.0.1/", "https://127.1/", "https://2130706433/", "https://0x7f000001/", "https://0x7f.0.0.1/",
		"https://0177.0.0.1/", "https://017700000001/", "https://10.0.0.1/",
		"https://169.254.169.254/", "https://172.30.0.1/", "https://192.168.77.1/", "https://0.0.0.0/",
		"https://127%2e0%2e0%2e1/", "https://1.1.1.1./",
		// IPv6 literals.
		"https://[::1]/", "https://[::ffff:127.0.0.1]/", "https://[fe80::1%25eth0]/", "https://[2606:4700::1111]/",
		// Internal and single-label names.
		"https://localhost/", "https://LOCALHOST./", "https://foo.localhost/", "https://searxng/",
		"https://searxng.searxng.svc.cluster.local/", "https://kubernetes.default.svc/", "https://metadata.google.internal/",
		"https://printer.local/", "https://nas.lan/", "https://router.home.arpa/", "https://x.onion/",
		"https://1.0.0.127.in-addr.arpa/",
		// The site's own domains.
		"https://example-site.org/", "https://git.example-site.org/", "https://GIT.Example-Site.ORG./x",
		// Malformed and smuggled names.
		"https://docs..cilium.io/", "https://-docs.cilium.io/", "https://docs_cilium.io/", "https://.cilium.io/",
		"https://docs.cilium.io\\@evil.example.net/", "https://docs.cilium.io /", "https://docs.cilium.io\t/",
		"https://docs.cilium.io\n.evil.example.net/", "https://docs.cilium.io\x00.evil.example.net/",
		"https://dоcs.cilium.io/", // Cyrillic о: non-ASCII refused, the xn-- form is what Jase approves
		"https://docs.cilium.io%2f@evil.example.net/", "https://evil.example.net%23@docs.cilium.io/",
		"https://docs.cilium.123/", "https://docs.cilium.0x1f/",
		"https:///docs.cilium.io/", "https://",
	} {
		if u, err := checkURL(raw, blocked); err == nil {
			t.Errorf("accepted %q as %s", raw, u)
		} else if !errors.As(err, new(*errRefused)) {
			t.Errorf("%q: refused without a reason for the model: %v", raw, err)
		}
	}
}

func TestCheckURLNormalizes(t *testing.T) {
	for raw, want := range map[string]string{
		"https://docs.cilium.io":                        "https://docs.cilium.io/",
		"https://Docs.Cilium.IO./en/stable/#routing":    "https://docs.cilium.io/en/stable/",
		"https://docs.cilium.io:443/a?b=c&d=e":          "https://docs.cilium.io/a?b=c&d=e",
		"HTTPS://docs.cilium.io/a%20b":                  "https://docs.cilium.io/a%20b",
		"https://xn--bcher-kva.example/":                "https://xn--bcher-kva.example/",
		"https://github.com/cilium/cilium/releases/tag": "https://github.com/cilium/cilium/releases/tag",
	} {
		u, err := checkURL(raw, nil)
		if err != nil {
			t.Errorf("%q refused: %v", raw, err)
			continue
		}
		if u.String() != want {
			t.Errorf("%q → %s, want %s", raw, u, want)
		}
	}
}

func TestPublicAddr(t *testing.T) {
	for _, s := range []string{
		"127.0.0.1", "10.1.2.3", "172.31.4.5", "172.17.9.9", "192.168.77.10", "169.254.169.254", "100.64.0.1",
		"0.0.0.0", "0.1.2.3", "255.255.255.255", "224.0.0.1", "240.0.0.1", "192.0.2.1", "198.18.0.1", "203.0.113.5",
		"::", "::1", "fe80::1", "fc00::1", "fd12:3456::1", "ff02::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"64:ff9b::a00:1", "64:ff9b:1::1", "2001::1", "2002:a00:1::1", "2001:db8::1", "100::1",
	} {
		if publicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s counted as public", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "104.16.0.1", "2606:4700::1111", "::ffff:1.1.1.1"} {
		if !publicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s refused", s)
		}
	}
}

func TestCheckDial(t *testing.T) {
	for _, a := range []string{"127.0.0.1:443", "10.0.0.1:443", "[::1]:443", "1.1.1.1:80", "1.1.1.1:8443", "garbage"} {
		if err := checkDial("tcp", a, nil); !errors.Is(err, errBlockedAddress) {
			t.Errorf("%s: %v", a, err)
		}
	}
	for _, a := range []string{"1.1.1.1:443", "[2606:4700::1111]:443"} {
		if err := checkDial("tcp", a, nil); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
}
