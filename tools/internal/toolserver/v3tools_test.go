// SPDX-License-Identifier: Apache-2.0

package toolserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/redact"
)

func TestOnlyReadToolsAndRedaction(t *testing.T) {
	tools := []mcp.Tool{
		{Name: "list_pods", Handler: func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"pod": "web-1", "ip": "10.1.2.3"}, nil
		}},
		{Name: "restart", Write: true, Handler: func(context.Context, json.RawMessage) (any, error) { return "restarted", nil }},
	}
	s := Server("cluster-read", "ops.read", "internal-private", tools, redact.Options{IPs: true}, nil, 10)
	if len(s.Tools) != 1 || s.Tools[0].Name != "list_pods" {
		t.Fatalf("tools exposed: %+v", s.Tools)
	}
	out, _ := s.Tools[0].Handler(context.Background(), nil)
	b, _ := json.Marshal(s.Redact(out))
	if strings.Contains(string(b), "10.1.2.3") {
		t.Fatalf("IP not redacted: %s", b)
	}
}
