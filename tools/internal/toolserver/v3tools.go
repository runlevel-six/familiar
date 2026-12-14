// SPDX-License-Identifier: Apache-2.0

// Package v3tools serves a broker's read-only MCP tools to v3 workers
// (V3_ONLY mode): the generic brokerkit.ToolServer with the broker's own
// redaction, configured from the environment like the research brokers.
package toolserver

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/brokerkit"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/redact"
)

// Server builds the v3 tool server from an MCP tool list. Write tools are
// left out: v3 read brokers never change anything.
func Server(broker, action, resultClass string, tools []mcp.Tool, opts redact.Options, cp *brokerkit.Client, perHour int) *brokerkit.ToolServer {
	var rt []brokerkit.ReadTool
	for _, t := range tools {
		if t.Write {
			continue
		}
		rt = append(rt, brokerkit.ReadTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema, Handler: t.Handler})
	}
	return &brokerkit.ToolServer{Broker: broker, Action: action, ResultClass: resultClass, Tools: rt, CP: cp,
		Limiter: brokerkit.NewLimiter(perHour), Now: time.Now,
		Redact: func(v any) any {
			out, err := redact.Value(v, opts)
			if err != nil {
				return map[string]string{"error": "result could not be redacted; withheld"}
			}
			return out
		}}
}

// Serve runs the v3 tool server until it fails. Environment: V3_DECIDE_URL,
// V3_BROKER_KEY_FILE, V3_LISTEN (:8090), V3_CALLS_PER_HOUR (120),
// V3_RESULT_CLASS (internal-private).
func Serve(log *slog.Logger, broker string, tools []mcp.Tool, opts redact.Options) error {
	decide := mcp.Env("V3_DECIDE_URL", "")
	if decide == "" {
		return errors.New("V3_ONLY needs V3_DECIDE_URL")
	}
	cp, err := brokerkit.New(decide, mcp.Env("V3_BROKER_KEY_FILE", "/secrets/v3-broker/key"))
	if err != nil {
		return err
	}
	perHour, err := strconv.Atoi(mcp.Env("V3_CALLS_PER_HOUR", "120"))
	if err != nil || perHour < 1 {
		return errors.New("V3_CALLS_PER_HOUR must be a positive integer")
	}
	s := Server(broker, "ops.read", mcp.Env("V3_RESULT_CLASS", "internal-private"), tools, opts, cp, perHour)
	log.Info("starting v3 only", "broker", broker, "tools", len(s.Tools), "result_class", s.ResultClass)
	hs := &http.Server{Addr: mcp.Env("V3_LISTEN", ":8090"), Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	return hs.ListenAndServe()
}
