// SPDX-License-Identifier: Apache-2.0

// stubmcp is M1 step 1's stand-in for the work-repo broker: a Streamable-HTTP
// MCP server on tools/internal/mcp with one read tool, one write tool and one
// tool meant for never_allow. It requires "Authorization: Bearer $TOKEN" and
// logs every request's method, MCP headers and whether the token matched
// (never the token itself), so we can see what Goose sends and when.
//
// The module path sits under familiar/tools only so it may import
// tools/internal; it is not part of go.work.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
)

type files struct {
	mu sync.Mutex
	m  map[string]string
}

func main() {
	log := mcp.NewLogger()
	token := os.Getenv("TOKEN")
	if token == "" {
		log.Error("TOKEN must be set")
		os.Exit(2)
	}
	fs := &files{m: map[string]string{
		"item.md": "# Item: upgrade the widget cache\n\nstatus: open\nphase: plan\n\nThe widget cache is slow on cold start.\n",
	}}
	s := &mcp.Server{
		Name:         "stubmcp",
		Version:      "m1",
		Instructions: "Files of one work item. read_file is safe; write_file changes the session branch.",
		Log:          log,
		Tools: []mcp.Tool{
			{
				Name: "list_files", Title: "List files", Description: "List the work item's files.",
				InputSchema: mcp.Object(map[string]any{}),
				Handler: func(_ context.Context, _ json.RawMessage) (any, error) {
					fs.mu.Lock()
					defer fs.mu.Unlock()
					var names []string
					for k := range fs.m {
						names = append(names, k)
					}
					sort.Strings(names)
					return map[string]any{"files": names}, nil
				},
			},
			{
				Name: "read_file", Title: "Read file", Description: "Read one file of the work item.",
				InputSchema: mcp.Object(map[string]any{"path": mcp.Str("file path, e.g. item.md")}, "path"),
				Handler: func(_ context.Context, args json.RawMessage) (any, error) {
					var a struct{ Path string }
					if err := mcp.Decode(args, &a); err != nil {
						return nil, err
					}
					fs.mu.Lock()
					defer fs.mu.Unlock()
					c, ok := fs.m[a.Path]
					if !ok {
						return nil, mcp.Errorf("no such file %q", a.Path)
					}
					return map[string]any{"path": a.Path, "content": c}, nil
				},
			},
			{
				Name: "write_file", Title: "Write file", Description: "Create or replace one file of the work item, on the session branch.",
				InputSchema: mcp.Object(map[string]any{"path": mcp.Str("file path, e.g. brief.md"), "content": mcp.Str("full new content")}, "path", "content"),
				Write:       true,
				Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
					var a struct{ Path, Content string }
					if err := mcp.Decode(args, &a); err != nil {
						return nil, err
					}
					fs.mu.Lock()
					fs.m[a.Path] = a.Content
					fs.mu.Unlock()
					log.Info("WRITE", "path", a.Path, "bytes", len(a.Content), "audit", mcp.AuditID(ctx))
					return map[string]any{"written": a.Path, "bytes": len(a.Content)}, nil
				},
			},
			{
				Name: "delete_file", Title: "Delete file", Description: "Delete one file of the work item.",
				InputSchema: mcp.Object(map[string]any{"path": mcp.Str("file path")}, "path"),
				Write:       true,
				Handler: func(_ context.Context, args json.RawMessage) (any, error) {
					var a struct{ Path string }
					if err := mcp.Decode(args, &a); err != nil {
						return nil, err
					}
					fs.mu.Lock()
					delete(fs.m, a.Path)
					fs.mu.Unlock()
					log.Warn("DELETE ran", "path", a.Path)
					return map[string]any{"deleted": a.Path}, nil
				},
			},
		},
	}
	inner := s.Handler()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var method string
		if r.Body != nil {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			r.Body = io.NopCloser(bytes.NewReader(b))
			var m struct{ Method string }
			_ = json.Unmarshal(b, &m)
			method = m.Method
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		ok := subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
		hdr := map[string]string{}
		for k, v := range r.Header {
			if k == "Authorization" {
				continue
			}
			hdr[k] = strings.Join(v, ",")
		}
		log.Info("REQ", "http", r.Method, "path", r.URL.Path, "rpc", method, "auth_ok", ok,
			"auth_present", r.Header.Get("Authorization") != "", "headers", hdr)
		if r.URL.Path == "/mcp" && !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	})
	addr := mcp.Env("LISTEN", "127.0.0.1:8099")
	log.Info("listening", "addr", addr)
	if err := http.ListenAndServe(addr, h); err != nil {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}
