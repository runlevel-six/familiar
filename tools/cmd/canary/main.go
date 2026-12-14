// SPDX-License-Identifier: Apache-2.0

// canary is the synthetic application Familiar's deployment effects are
// proven on (ADR-0016, M4.3/M4.5): nothing depends on it, and its health can
// be made to fail on purpose. Its configuration comes only from its
// deploy repository (env), so a change there is a change Familiar deploys.
//
//	GET /         the message and version
//	GET /healthz  200, unless HEALTHY=false (a deliberately broken release)
package main

import (
	"fmt"
	"net/http"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
)

var version = "dev"

func handler(message, healthy string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "familiar canary %s: %s\n", version, message)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if healthy == "false" {
			http.Error(w, "unhealthy on purpose (HEALTHY=false)", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

func main() {
	log := mcp.NewLogger()
	addr := mcp.Env("LISTEN", ":8080")
	h := handler(mcp.Env("MESSAGE", "hello"), mcp.Env("HEALTHY", "true"))
	log.Info("listening", "addr", addr, "version", version)
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Error("fatal", "err", err.Error())
	}
}
