// SPDX-License-Identifier: Apache-2.0

// Package registry is a minimal, read-only OCI distribution client: resolve an
// image digest to one platform's layers, and stream a layer. Standard library
// only. It speaks the token flow registries use for pulls (a Bearer challenge,
// answered anonymously or with a pull credential from a Docker config), follows
// blob redirects to the registries' storage hosts, and checks every manifest
// and blob against its digest: content is addressed, so a registry, CDN or
// network path can't substitute bytes unnoticed.
package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// Media types a manifest can have.
const (
	mtOCIIndex       = "application/vnd.oci.image.index.v1+json"
	mtDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	mtOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	mtDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

var accept = strings.Join([]string{mtOCIIndex, mtDockerList, mtOCIManifest, mtDockerManifest}, ",")

// MaxManifest bounds a manifest or index body.
const MaxManifest = 4 << 20

var (
	digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	repoRe   = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)
	hostRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]{1,5})?$`)
)

// Ref is one image, by digest.
type Ref struct {
	Registry string // API host, e.g. registry-1.docker.io
	Repo     string // e.g. library/traefik
	Digest   string // sha256:…
}

func (r Ref) String() string { return r.Registry + "/" + r.Repo + "@" + r.Digest }

// ParseImageID parses a container status imageID, which is a repository
// digest such as docker.io/library/traefik@sha256:… (containerd) and may carry
// a docker-pullable:// prefix. Docker Hub names are normalised to the API
// host and the library/ prefix.
func ParseImageID(s string) (Ref, error) {
	s = strings.TrimPrefix(s, "docker-pullable://")
	name, dig, ok := strings.Cut(s, "@")
	if !ok || !digestRe.MatchString(dig) {
		return Ref{}, fmt.Errorf("image ID %q has no sha256 digest", s)
	}
	host, repo, ok := strings.Cut(name, "/")
	if !ok || !(strings.ContainsAny(host, ".:") || host == "localhost") {
		host, repo = "docker.io", name
	}
	if host == "docker.io" || host == "index.docker.io" {
		host = "registry-1.docker.io"
	}
	if host == "registry-1.docker.io" && !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	if !hostRe.MatchString(host) || !repoRe.MatchString(repo) {
		return Ref{}, fmt.Errorf("image ID %q: bad registry or repository", s)
	}
	return Ref{Registry: host, Repo: repo, Digest: dig}, nil
}

// Basic is a pull credential for one registry.
type Basic struct{ User, Pass string }

// ParseDockerConfig reads a kubernetes.io/dockerconfigjson Secret's
// .dockerconfigjson: {"auths": {host: {"auth": base64(user:pass)} or
// {"username", "password"}}}. Docker Hub keys are normalised to its API host.
func ParseDockerConfig(b []byte) (map[string]Basic, error) {
	var cfg struct {
		Auths map[string]struct {
			Auth     string `json:"auth"`
			Username string `json:"username"`
			Password string `json:"password"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("docker config: %w", err)
	}
	out := map[string]Basic{}
	for k, a := range cfg.Auths {
		host := k
		if u, err := url.Parse(k); err == nil && u.Host != "" {
			host = u.Host
		}
		if host == "docker.io" || host == "index.docker.io" {
			host = "registry-1.docker.io"
		}
		c := Basic{User: a.Username, Pass: a.Password}
		if a.Auth != "" {
			raw, err := base64.StdEncoding.DecodeString(a.Auth)
			if err != nil {
				return nil, fmt.Errorf("docker config: auth for %s: %w", host, err)
			}
			u, p, ok := strings.Cut(string(raw), ":")
			if !ok {
				return nil, fmt.Errorf("docker config: auth for %s isn't user:password", host)
			}
			c = Basic{User: u, Pass: p}
		}
		out[host] = c
	}
	return out, nil
}

// Layer is one layer descriptor.
type Layer struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

// Client pulls from the registries in Allowed only.
type Client struct {
	HTTP    *http.Client
	Creds   map[string]Basic
	Allowed map[string]bool
	OS      string // default linux
	Arch    string // default amd64

	mu     sync.Mutex
	tokens map[string]string // registry + "/" + repo -> bearer token
}

// ErrNotAllowed means the image's registry isn't in Allowed.
var ErrNotAllowed = errors.New("registry not allowed")

// Layers resolves ref (an index or a manifest) to one platform's manifest and
// returns its layers in order, bottom first.
func (c *Client) Layers(ctx context.Context, ref Ref) ([]Layer, error) {
	if !c.Allowed[ref.Registry] {
		return nil, fmt.Errorf("%s: %w", ref.Registry, ErrNotAllowed)
	}
	body, mt, err := c.manifest(ctx, ref, ref.Digest)
	if err != nil {
		return nil, err
	}
	if mt == mtOCIIndex || mt == mtDockerList || (mt == "" && bytes.Contains(body, []byte(`"manifests"`))) {
		var idx struct {
			Manifests []struct {
				Digest   string `json:"digest"`
				Platform struct {
					OS           string `json:"os"`
					Architecture string `json:"architecture"`
				} `json:"platform"`
			} `json:"manifests"`
		}
		if err := json.Unmarshal(body, &idx); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		want := ""
		for _, m := range idx.Manifests {
			if m.Platform.OS == c.os() && m.Platform.Architecture == c.arch() && digestRe.MatchString(m.Digest) {
				want = m.Digest
				break
			}
		}
		if want == "" {
			return nil, fmt.Errorf("no %s/%s manifest in the index", c.os(), c.arch())
		}
		if body, _, err = c.manifest(ctx, ref, want); err != nil {
			return nil, err
		}
	}
	var m struct {
		Layers []Layer `json:"layers"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	for _, l := range m.Layers {
		if !digestRe.MatchString(l.Digest) {
			return nil, fmt.Errorf("layer digest %q", l.Digest)
		}
	}
	return m.Layers, nil
}

func (c *Client) os() string {
	if c.OS == "" {
		return "linux"
	}
	return c.OS
}

func (c *Client) arch() string {
	if c.Arch == "" {
		return "amd64"
	}
	return c.Arch
}

func (c *Client) manifest(ctx context.Context, ref Ref, digest string) ([]byte, string, error) {
	resp, err := c.get(ctx, ref, "/manifests/"+digest, accept)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxManifest+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) > MaxManifest {
		return nil, "", errors.New("manifest too large")
	}
	sum := sha256.Sum256(body)
	if "sha256:"+hex.EncodeToString(sum[:]) != digest {
		return nil, "", fmt.Errorf("manifest %s: content doesn't match its digest", digest)
	}
	mt, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	return body, strings.TrimSpace(mt), nil
}

// Blob streams one layer. The returned reader fails at EOF if the bytes don't
// match the digest, so a caller that reads to the end has verified them.
func (c *Client) Blob(ctx context.Context, ref Ref, digest string) (io.ReadCloser, error) {
	if !c.Allowed[ref.Registry] {
		return nil, fmt.Errorf("%s: %w", ref.Registry, ErrNotAllowed)
	}
	if !digestRe.MatchString(digest) {
		return nil, fmt.Errorf("blob digest %q", digest)
	}
	resp, err := c.get(ctx, ref, "/blobs/"+digest, "*/*")
	if err != nil {
		return nil, err
	}
	return &verified{rc: resp.Body, h: sha256.New(), want: digest}, nil
}

type verified struct {
	rc   io.ReadCloser
	h    hash.Hash
	want string
}

// ErrDigestMismatch means a blob's bytes didn't hash to its digest.
var ErrDigestMismatch = errors.New("blob content doesn't match its digest")

func (v *verified) Read(p []byte) (int, error) {
	n, err := v.rc.Read(p)
	v.h.Write(p[:n])
	if err == io.EOF && "sha256:"+hex.EncodeToString(v.h.Sum(nil)) != v.want {
		return n, ErrDigestMismatch
	}
	return n, err
}

func (v *verified) Close() error { return v.rc.Close() }

// get requests path under the repository, answering a Bearer (or Basic)
// challenge once. Redirects are followed by the HTTP client, which drops the
// Authorization header when the host changes.
func (c *Client) get(ctx context.Context, ref Ref, path, acc string) (*http.Response, error) {
	u := "https://" + ref.Registry + "/v2/" + ref.Repo + path
	key := ref.Registry + "/" + ref.Repo
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", acc)
		c.mu.Lock()
		tok := c.tokens[key]
		c.mu.Unlock()
		if tok != "" {
			req.Header.Set("Authorization", tok)
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		ch := resp.Header.Get("WWW-Authenticate")
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || attempt > 0 {
			return nil, fmt.Errorf("%s%s: %s", ref.Registry, path, resp.Status)
		}
		auth, err := c.answer(ctx, ref, ch)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		if c.tokens == nil {
			c.tokens = map[string]string{}
		}
		c.tokens[key] = auth
		c.mu.Unlock()
	}
	return nil, errors.New("unreachable")
}

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// answer turns a WWW-Authenticate challenge into an Authorization value.
func (c *Client) answer(ctx context.Context, ref Ref, challenge string) (string, error) {
	cred, hasCred := c.Creds[ref.Registry]
	scheme, params, _ := strings.Cut(challenge, " ")
	switch strings.ToLower(scheme) {
	case "basic":
		if !hasCred {
			return "", fmt.Errorf("%s wants a login and no credential is configured", ref.Registry)
		}
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(cred.User+":"+cred.Pass)), nil
	case "bearer":
	default:
		return "", fmt.Errorf("%s: unsupported auth challenge %q", ref.Registry, scheme)
	}
	p := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(params, -1) {
		p[m[1]] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host == "" {
		return "", fmt.Errorf("%s: bad token realm %q", ref.Registry, p["realm"])
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	q.Set("scope", "repository:"+ref.Repo+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	// The credential goes only to the registry's own token service, never
	// to another host: the realm must be the registry or a subdomain of the
	// registry's parent domain (auth.docker.io for registry-1.docker.io).
	if hasCred && sameSite(realm.Hostname(), ref.Registry) {
		req.SetBasicAuth(cred.User, cred.Pass)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s token: %s", ref.Registry, resp.Status)
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t); err != nil {
		return "", fmt.Errorf("%s token: %w", ref.Registry, err)
	}
	tok := t.Token
	if tok == "" {
		tok = t.AccessToken
	}
	if tok == "" {
		return "", fmt.Errorf("%s token: empty", ref.Registry)
	}
	return "Bearer " + tok, nil
}

// sameSite reports whether two hosts share their last two labels.
func sameSite(a, b string) bool {
	last2 := func(h string) string {
		h, _, _ = strings.Cut(h, ":")
		parts := strings.Split(h, ".")
		if len(parts) < 2 {
			return h
		}
		return strings.Join(parts[len(parts)-2:], ".")
	}
	return last2(a) == last2(b)
}
