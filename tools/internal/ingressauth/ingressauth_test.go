// SPDX-License-Identifier: Apache-2.0

package ingressauth

import "testing"

func TestTraefikMiddlewares(t *testing.T) {
	forwardAuthMiddlewares = names("traefik-authelia@kubernetescrd")
	allowlistMiddlewares = names(" traefik-lan@kubernetescrd ,")
	for _, tt := range []struct {
		a         Access
		auth      string
		allowlist bool
	}{
		{Access{NginxAuthURL: "http://authelia/api/authz/forward-auth"}, ForwardAuth, false},
		{Access{TraefikMiddlewares: "traefik-authelia@kubernetescrd"}, ForwardAuth, false},
		{Access{TraefikMiddlewares: "traefik-redirect-https@kubernetescrd, traefik-authelia@kubernetescrd"}, ForwardAuth, false},
		{Access{TraefikMiddlewares: "traefik-lan@kubernetescrd"}, Unknown, true},
		{Access{TraefikMiddlewares: "app-something@kubernetescrd"}, Unknown, false},
		// A name that only contains a listed one is not it.
		{Access{TraefikMiddlewares: "traefik-authelia@kubernetescrd-x"}, Unknown, false},
		{Access{NginxWhitelist: "10.0.0.0/8"}, None, true},
		{Access{}, None, false},
	} {
		if got := tt.a.Auth(); got != tt.auth {
			t.Errorf("%+v: auth %s, want %s", tt.a, got, tt.auth)
		}
		if got := tt.a.SourceAllowlist(); got != tt.allowlist {
			t.Errorf("%+v: allowlist %v, want %v", tt.a, got, tt.allowlist)
		}
	}
}
