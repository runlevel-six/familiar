// SPDX-License-Identifier: Apache-2.0

// Package ingressauth says how an Ingress route is guarded, from a fixed set
// of annotations: whether it requires a login and whether it limits client
// addresses. cluster-read (ingresses) and vuln-read (exposure) share it, so
// the two tools always agree. No other annotation is decoded.
package ingressauth

import (
	"os"
	"strings"
)

// The site names the Traefik middlewares that require a login or limit client
// addresses (comma-separated, as Ingresses reference them, for example
// "traefik-authelia@kubernetescrd"). A middleware named in neither list
// leaves the route's auth "unknown": a name alone proves nothing.
var (
	forwardAuthMiddlewares = names(os.Getenv("FORWARD_AUTH_MIDDLEWARES"))
	allowlistMiddlewares   = names(os.Getenv("ALLOWLIST_MIDDLEWARES"))
)

func names(s string) map[string]bool {
	out := map[string]bool{}
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out[n] = true
		}
	}
	return out
}

// anyIn reports whether a middlewares annotation names one of set.
func anyIn(annotation string, set map[string]bool) bool {
	for _, n := range strings.Split(annotation, ",") {
		if set[strings.TrimSpace(n)] {
			return true
		}
	}
	return false
}

// Access holds the only annotations decoded: the ingress-nginx ones (which
// Traefik's ingress-nginx provider reads) and Traefik's own. Decode an
// Ingress's metadata.annotations straight into it. Values other than the
// middleware and entrypoint names must never leave the process; Auth and
// SourceAllowlist are derived from them.
type Access struct {
	NginxAuthURL       string `json:"nginx.ingress.kubernetes.io/auth-url"`
	NginxAuthType      string `json:"nginx.ingress.kubernetes.io/auth-type"`
	NginxAllowlist     string `json:"nginx.ingress.kubernetes.io/allowlist-source-range"`
	NginxWhitelist     string `json:"nginx.ingress.kubernetes.io/whitelist-source-range"`
	TraefikMiddlewares string `json:"traefik.ingress.kubernetes.io/router.middlewares"`
	TraefikEntrypoints string `json:"traefik.ingress.kubernetes.io/router.entrypoints"`
}

// Auth values.
const (
	ForwardAuth = "forward_auth" // an external login check, such as Authelia
	Basic       = "basic"
	Unknown     = "unknown" // only Traefik middlewares are named; one may require login
	None        = "none"
)

// Auth says how the route requires login.
func (a Access) Auth() string {
	switch {
	case a.NginxAuthURL != "":
		return ForwardAuth
	case strings.EqualFold(strings.TrimSpace(a.NginxAuthType), "basic"):
		return Basic
	case anyIn(a.TraefikMiddlewares, forwardAuthMiddlewares):
		return ForwardAuth
	case a.TraefikMiddlewares != "":
		return Unknown
	}
	return None
}

// SourceAllowlist is true when the route limits client addresses.
func (a Access) SourceAllowlist() bool {
	return a.NginxAllowlist != "" || a.NginxWhitelist != "" || anyIn(a.TraefikMiddlewares, allowlistMiddlewares)
}
