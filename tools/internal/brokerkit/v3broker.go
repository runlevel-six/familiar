// SPDX-License-Identifier: Apache-2.0

// Package v3broker lets a familiar tool broker serve v3 workers: it asks the
// v3 control plane's broker API (POST /b/decide) whether an execution may do
// one thing, presenting the worker's broker token and its own broker key.
// The control plane derives who is asking from the token; the broker sends
// only the action, the resource and the destination it would reach.
// Anything but an explicit allow — including no answer — is a refusal.
package brokerkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type Client struct {
	DecideURL string // http(s)://…/b/decide
	Key       string // this broker's key (the control plane holds its hash)
	HTTP      *http.Client
}

// New reads the broker key from a file (never from the environment).
func New(decideURL, keyFile string) (*Client, error) {
	b, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(string(b))
	if len(key) < 24 {
		return nil, errors.New("v3 broker key shorter than 24 bytes")
	}
	return &Client{DecideURL: decideURL, Key: key,
		HTTP: &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}}, nil
}

type Request struct {
	ExecutionToken string         `json:"execution_token"`
	OperationID    string         `json:"operation_id"`
	Action         string         `json:"action"`
	Resource       map[string]any `json:"resource"`
	DestinationID  string         `json:"destination_id,omitempty"`
	ResultClass    string         `json:"result_class,omitempty"`
}

type Decision struct {
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason"`
	Assignment string `json:"assignment"`
	Execution  int64  `json:"execution"`
	Policy     string `json:"policy_version"`
}

var ErrUnavailable = errors.New("authorization unavailable")

// Decide returns the control plane's decision; err means none was had.
func (c *Client) Decide(ctx context.Context, r Request) (Decision, error) {
	var d Decision
	body, _ := json.Marshal(r)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.DecideURL, bytes.NewReader(body))
	if err != nil {
		return d, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return d, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return d, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&d); err != nil {
		return d, fmt.Errorf("%w: unreadable answer", ErrUnavailable)
	}
	return d, nil
}

// Binding is what the control plane says one credential may do with a
// build (POST /b/build, M3): which repository, which branch it may push
// (none for a verifier), which commit a verifier may fetch.
type Binding struct {
	Assignment string `json:"assignment"`
	Repo       string `json:"repo"`
	Upstream   string `json:"upstream"` // github:<owner>/<name>
	BaseBranch string `json:"base_branch"`
	PushBranch string `json:"push_branch"`
	Commit     string `json:"commit"`
	Execution  int64  `json:"execution"`
	// Private: a private GitHub repository (X-3). The broker reads it with
	// the read-only App, pushes the build's branch into the repository
	// itself (no fork) for forge:github-private, and refuses unless GitHub
	// says the repository is private.
	Private bool `json:"private"`
}

// ErrRefused: the control plane answered, and the answer was no.
var ErrRefused = errors.New("refused by the control plane")

// Binding asks the control plane (POST /b/build, beside DecideURL) what a
// builder's broker token or a verifier's token may do.
func (c *Client) Binding(ctx context.Context, token string) (Binding, error) {
	var b Binding
	u := strings.TrimSuffix(c.DecideURL, "/decide") + "/build"
	body, _ := json.Marshal(map[string]string{"token": token})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return b, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return b, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusForbidden:
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&e)
		return b, fmt.Errorf("%w: %s", ErrRefused, e.Error)
	case resp.StatusCode != http.StatusOK:
		return b, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&b); err != nil {
		return b, fmt.Errorf("%w: unreadable answer", ErrUnavailable)
	}
	return b, nil
}

// RepoListing is one of the policy's GitHub repositories (ADR-0020).
type RepoListing struct {
	ID            string `json:"id"`
	Upstream      string `json:"upstream"` // github:<owner>/<name>
	DefaultBranch string `json:"default_branch"`
	ContextClass  string `json:"context_class"`
	Private       bool   `json:"private"`
}

// Repos asks the control plane (POST /b/repos, beside DecideURL) for the
// policy's GitHub repositories: all of them with no token, or those an
// execution may read (repo.read) with its broker token.
func (c *Client) Repos(ctx context.Context, executionToken string) ([]RepoListing, error) {
	u := strings.TrimSuffix(c.DecideURL, "/decide") + "/repos"
	body, _ := json.Marshal(map[string]string{"execution_token": executionToken})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusForbidden:
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&e)
		return nil, fmt.Errorf("%w: %s", ErrRefused, e.Error)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	var out struct {
		Repos []RepoListing `json:"repos"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: unreadable answer", ErrUnavailable)
	}
	return out.Repos, nil
}

// BearerToken reads the worker's broker token from Authorization.
func BearerToken(r *http.Request) string {
	t, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(t)
}

// WriteJSON writes a JSON answer with no caching.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Limiter bounds calls per execution per hour (rate abuse, T-08).
type Limiter struct {
	PerHour int
	mu      chan struct{}
	seen    map[int64][]time.Time
}

func NewLimiter(perHour int) *Limiter {
	return &Limiter{PerHour: perHour, mu: make(chan struct{}, 1), seen: map[int64][]time.Time{}}
}

func (l *Limiter) Allow(execution int64, now time.Time) bool {
	l.mu <- struct{}{}
	defer func() { <-l.mu }()
	keep := l.seen[execution][:0]
	for _, t := range l.seen[execution] {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= l.PerHour {
		l.seen[execution] = keep
		return false
	}
	l.seen[execution] = append(keep, now)
	return true
}
