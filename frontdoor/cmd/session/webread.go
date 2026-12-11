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
	"net/url"
	"strings"
	"time"
)

// webRead is web-read's owner API (milestone 3): the site requests a
// session made, and the owner's decisions on them. Its own port and bearer
// token, admitted by policy from this service only. Every decision names the
// Authelia user who made it.
type webRead struct {
	base  string // http://web-read.familiar-tools.svc.cluster.local:8081
	token string
	http  *http.Client
}

// siteRequest is a pending request, as the owner API lists it.
type siteRequest struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`   // site, url
	Target  string    `json:"target"` // a host, or a whole URL
	Reason  string    `json:"reason"`
	Session string    `json:"session"`
	Project string    `json:"project"`
	Item    string    `json:"item"`
	At      time.Time `json:"at"`
}

// siteApproval is an approval in force.
type siteApproval struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	Target  string    `json:"target"`
	Scope   string    `json:"scope"` // day, days, item
	Project string    `json:"project,omitempty"`
	Item    string    `json:"item,omitempty"`
	Expires time.Time `json:"expires"`
	By      string    `json:"by"`
}

type webState struct {
	Pending   []siteRequest  `json:"pending"`
	Approvals []siteApproval `json:"approvals"`
	Standing  []string       `json:"standing"`
}

func (w *webRead) do(ctx context.Context, method, path string, in, out any) error {
	if w == nil || w.base == "" {
		return errors.New("web-read isn't configured for this service")
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, w.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+w.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := w.http.Do(req)
	if err != nil {
		return fmt.Errorf("web-read: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return fmt.Errorf("web-read: %s", e.Error)
		}
		return fmt.Errorf("web-read: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data[:min(len(data), 200)])))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// state lists one session's pending requests, and every approval in force.
func (w *webRead) state(ctx context.Context, session string) (*webState, error) {
	var st webState
	if err := w.do(ctx, http.MethodGet, "/owner/state?session="+url.QueryEscape(session), nil, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// decide approves (scope day, days or item) or declines a request.
func (w *webRead) decide(ctx context.Context, id, decision, scope string, days int, by string) error {
	return w.do(ctx, http.MethodPost, "/owner/decide", map[string]any{"id": id, "decision": decision, "scope": scope, "days": days, "by": by}, nil)
}
