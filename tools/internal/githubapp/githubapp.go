// SPDX-License-Identifier: Apache-2.0

// Package githubapp mints GitHub App installation tokens (DESIGN §9.1a, D42):
// an RS256 JWT signed with the App's private key buys an hour-long token for
// one installation. Tokens are cached per account until five minutes before
// they expire. Standard library only.
package githubapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// App is one GitHub App.
type App struct {
	ID   int64
	Key  *rsa.PrivateKey
	API  string // https://api.github.com
	HTTP *http.Client
	Now  func() time.Time

	mu    sync.Mutex
	cache map[string]cached // by lower-case account login
}

type cached struct {
	token string
	exp   time.Time
}

// ParseKey reads a PEM private key as GitHub issues them (PKCS#1), or PKCS#8.
func ParseKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode(pemBytes)
	if b == nil {
		return nil, errors.New("no PEM block")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, fmt.Errorf("not an RSA private key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("not an RSA private key")
	}
	return rk, nil
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// JWT returns a token that authenticates as the App itself, valid for nine
// minutes (GitHub allows ten), backdated a minute for clock drift.
func (a *App) JWT() (string, error) {
	now := a.now().Unix()
	enc := base64.RawURLEncoding
	h := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	p := enc.EncodeToString(fmt.Appendf(nil, `{"iat":%d,"exp":%d,"iss":"%d"}`, now-60, now+540, a.ID))
	sum := sha256.Sum256([]byte(h + "." + p))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return h + "." + p + "." + enc.EncodeToString(sig), nil
}

// InstallationToken returns a token for the App's installation on account.
func (a *App) InstallationToken(ctx context.Context, account string) (string, error) {
	k := strings.ToLower(account)
	a.mu.Lock()
	if c, ok := a.cache[k]; ok && a.now().Before(c.exp.Add(-5*time.Minute)) {
		a.mu.Unlock()
		return c.token, nil
	}
	a.mu.Unlock()

	jwt, err := a.JWT()
	if err != nil {
		return "", err
	}
	var insts []struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
	}
	if err := a.call(ctx, http.MethodGet, "/app/installations?per_page=100", jwt, &insts); err != nil {
		return "", fmt.Errorf("listing installations: %w", err)
	}
	var id int64
	for _, in := range insts {
		if strings.EqualFold(in.Account.Login, account) {
			id = in.ID
		}
	}
	if id == 0 {
		return "", fmt.Errorf("app %d has no installation on %s", a.ID, account)
	}
	var tok struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := a.call(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", jwt, &tok); err != nil {
		return "", fmt.Errorf("minting the installation token: %w", err)
	}
	if tok.Token == "" {
		return "", errors.New("minting the installation token: empty token")
	}
	a.mu.Lock()
	if a.cache == nil {
		a.cache = map[string]cached{}
	}
	a.cache[k] = cached{tok.Token, tok.ExpiresAt}
	a.mu.Unlock()
	return tok.Token, nil
}

func (a *App) call(ctx context.Context, method, path, jwt string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.API, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	c := a.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d: %.200s", resp.StatusCode, body)
	}
	return json.Unmarshal(body, out)
}
