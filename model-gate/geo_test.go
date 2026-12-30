// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func geoJSON(geo string) string {
	return `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":1000,"output_tokens":100,"inference_geo":"` + geo + `"}}`
}

// ADR-0028: only work the control plane calls public may be processed outside
// the US, whatever the client asks for.
func TestInferenceGeoFollowsTheControlPlane(t *testing.T) {
	const base = (1000*4 + 100*20) / 1e6
	for name, c := range map[string]struct {
		decision string // extra fields of the control plane's answer
		body     string
		byClass  bool
		want     string // the field sent upstream ("" = absent)
		cost     float64
	}{
		"public":                          {`,"public":true`, "", true, "global", base},
		"not public":                      {`,"public":false`, "", true, "us", base * 1.1},
		"an older control plane":          {``, "", true, "us", base * 1.1},
		"a client asking for global":      {``, `,"inference_geo":"global"`, true, "us", base * 1.1},
		"a client asking for us":          {`,"public":true`, `,"inference_geo":"us"`, true, "global", base},
		"the setting off leaves it as is": {`,"public":true`, "", false, "", base},
	} {
		t.Run(name, func(t *testing.T) {
			var settled float64
			cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if r.URL.Path == "/b/settle" {
					var m map[string]any
					_ = json.Unmarshal(b, &m)
					for _, v := range m {
						if f, ok := v.(float64); ok {
							settled = f
						}
					}
				}
				_, _ = io.WriteString(w, `{"ok":true,"live":true,"outcome":"allow","assignment":"a","execution":7`+c.decision+`}`)
			}))
			defer cp.Close()
			var sent map[string]any
			h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {}, func(cfg *Config) {
				cfg.ControlPlane = &ControlPlane{DecideURL: cp.URL + "/b/decide", BrokerKeyFile: "unused", Destination: "frontier-api"}
				cfg.Roles[0].ExecutionTokens = true
				if c.byClass {
					cfg.Roles[0].InferenceGeo = "by_class"
				}
			})
			h.gate.cfg.ControlPlane.key, h.gate.cpClient = "broker-key", cp.Client()
			h.upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&sent)
				geo, _ := sent["inference_geo"].(string)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, geoJSON(geo))
			})
			body := `{"model":"claude-opus-5-5","max_tokens":1000,"messages":[{"role":"user","content":"hi"}]` + c.body + `}`
			if rr := h.do(t, "POST", "/v1/messages", body, map[string]string{"X-Api-Key": "exec"}); rr.Code != 200 {
				t.Fatalf("%d %s", rr.Code, rr.Body)
			}
			if got, _ := sent["inference_geo"].(string); got != c.want {
				t.Fatalf("sent %q, want %q", got, c.want)
			}
			if settled < c.cost*0.999 || settled > c.cost*1.001 {
				t.Fatalf("settled %v, want %v", settled, c.cost)
			}
			if c.want != "" && !strings.Contains(h.logs.String(), `"inference_geo":"`+c.want+`"`) {
				t.Fatalf("not in the audit: %s", h.logs)
			}
		})
	}
}

func TestInferenceGeoConfig(t *testing.T) {
	base := func() *Config {
		return &Config{Upstream: "https://api.example", Prices: testPrices, Roles: []Role{{Name: "r", Listen: ":1", KeyFile: "k",
			Models: []string{"claude-opus-5-5"}, MaxTokensPerRequest: 10, AllowedBetas: []string{}}}}
	}
	for name, mut := range map[string]func(*Config){
		"by_class without execution tokens": func(c *Config) { c.Roles[0].InferenceGeo = "by_class" },
		"another value":                     func(c *Config) { c.Roles[0].InferenceGeo = "global" },
		"a discount":                        func(c *Config) { c.USMultiplier = 0.5 },
	} {
		c := base()
		mut(c)
		if c.validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if c := base(); c.validate() != nil || c.USMultiplier != 1.1 {
		t.Fatalf("default multiplier %v", c.USMultiplier)
	}
}
