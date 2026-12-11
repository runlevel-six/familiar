// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// profile is the engine's fixed configuration for this session's profile
// (D57): a read-only mount the supervisor copies into the engine's config
// directory at start, because Goose needs its permission.yaml writable (a
// read-only one makes it panic and hang, step 1). After every turn the copy
// is compared with the mount; a difference means something rewrote the
// engine's rules mid-session, and the session ends.
type profile struct {
	src      string   // the read-only mount
	dest     string   // the engine's config directory ($GOOSE_PATH_ROOT/config)
	files    []string // the files that make the profile
	logsGlob string   // engine request logs to delete ($GOOSE_PATH_ROOT/state/logs/llm_request.*.jsonl)
}

func (p *profile) install() error {
	if err := os.MkdirAll(p.dest, 0o700); err != nil {
		return err
	}
	for _, f := range p.files {
		b, err := os.ReadFile(filepath.Join(p.src, f))
		if err != nil {
			return fmt.Errorf("profile %s: %w", f, err)
		}
		if err := os.WriteFile(filepath.Join(p.dest, f), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// check returns an error naming the first file that differs from the profile.
func (p *profile) check() error {
	for _, f := range p.files {
		want, err := os.ReadFile(filepath.Join(p.src, f))
		if err != nil {
			return fmt.Errorf("profile %s: %w", f, err)
		}
		got, err := os.ReadFile(filepath.Join(p.dest, f))
		if err != nil {
			return fmt.Errorf("engine's %s: %w", f, err)
		}
		if !bytes.Equal(want, got) {
			return fmt.Errorf("engine's %s no longer matches the profile", f)
		}
	}
	return nil
}

// prune deletes the engine's full request logs (prompts and tool results in
// clear; nothing reads them), returning how many it removed.
func (p *profile) prune() (int, error) {
	if p.logsGlob == "" {
		return 0, nil
	}
	files, err := filepath.Glob(p.logsGlob)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, f := range files {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return n, err
		}
		n++
	}
	return n, nil
}

// mcpServer is one of a profile's MCP servers, from its mcp.json.
type mcpServer struct {
	Name      string   `json:"name"`      // the extension name its rules use (work__write_file)
	URL       string   `json:"url"`       // ${BROKER_URL} stands for the broker's address
	WorkToken bool     `json:"workToken"` // send the session's work token (the broker only)
	WebToken  bool     `json:"webToken"`  // send the session's web token (web-search, web-read)
	Tools     []string `json:"tools"`     // tools it must list before a session starts
}

var serverNameRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

// loadServers reads the profile's mcp.json. Names are short and plain, since
// Goose's rules key tools as <name>__<tool>; URLs are cluster services.
func loadServers(file, brokerURL string) ([]mcpServer, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var out []mcpServer
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	seen := map[string]bool{}
	for i, sv := range out {
		sv.URL = strings.ReplaceAll(sv.URL, "${BROKER_URL}", brokerURL)
		if !serverNameRe.MatchString(sv.Name) || seen[sv.Name] || !strings.HasPrefix(sv.URL, "http://") || len(sv.Tools) == 0 {
			return nil, fmt.Errorf("%s: server %d (%q) needs a plain unique name, an http:// URL and its tools", file, i, sv.Name)
		}
		if sv.WorkToken && sv.WebToken {
			return nil, fmt.Errorf("%s: server %q may take one token, not both", file, sv.Name)
		}
		seen[sv.Name] = true
		out[i] = sv
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no servers", file)
	}
	return out, nil
}

// probeBroker checks one of the profile's MCP servers the way Goose will
// talk to it, with the session's token for it, if it takes one. Goose starts a
// session even when a server fails, and drops its tools without a word
// (M1 step 1): seen 2026-12-10, when repo-read and drafts, built before our
// library sent the discover result's caching hints, were dropped while a
// plain tools/list still answered. So: the 2026-07-28 handshake Goose uses
// (server/discover, then tools/list, with the protocol's headers), the
// caching hints its client requires, and every tool the profile names.
func probeBroker(ctx context.Context, client *http.Client, url, workToken string, need []string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var disc struct {
		TTL   *json.RawMessage `json:"ttlMs"`
		Scope string           `json:"cacheScope"`
	}
	if err := modernCall(ctx, client, url, workToken, 1, "server/discover", &disc); err != nil {
		return err
	}
	if disc.TTL == nil || disc.Scope == "" {
		return errors.New("its discover result lacks the caching hints (ttlMs, cacheScope) Goose's client requires: rebuild it on the current MCP library")
	}
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := modernCall(ctx, client, url, workToken, 2, "tools/list", &list); err != nil {
		return err
	}
	have := map[string]bool{}
	for _, t := range list.Tools {
		have[t.Name] = true
	}
	for _, n := range need {
		if !have[n] {
			return fmt.Errorf("lacks tool %s", n)
		}
	}
	return nil
}

// modernVersion is the MCP version Goose 1.61.1 speaks (M1 step 1).
const modernVersion = "2026-07-28"

func modernCall(ctx context.Context, client *http.Client, url, workToken string, id int, method string, out any) error {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":{"_meta":{"io.modelcontextprotocol/protocolVersion":%q,"io.modelcontextprotocol/clientInfo":{"name":"familiar-supervisor","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`, id, method, modernVersion)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", modernVersion)
	req.Header.Set("Mcp-Method", method)
	if workToken != "" {
		req.Header.Set("Authorization", "Bearer "+workToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("unreachable: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered HTTP %d", method, resp.StatusCode)
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("bad %s answer: %w", method, err)
	}
	if env.Error != nil {
		return fmt.Errorf("%s refused: %s", method, env.Error.Message)
	}
	return json.Unmarshal(env.Result, out)
}
