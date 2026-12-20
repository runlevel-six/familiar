// Package push sends content-free Web Push notices to the owner's devices
// (ADR-0023 §6). A notice carries no payload: the device's service worker
// fetches what to show from the front door after sign-in, so nothing from a
// conversation passes through a browser vendor's push service. Requests are
// signed with VAPID (RFC 8292); with no payload there is nothing to encrypt
// (RFC 8291 applies only to a body).
package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var b64 = base64.RawURLEncoding

// Hosts are the push services a subscription may name: Apple (Safari and
// installed web apps on iOS), Google (Chrome, Android), Mozilla (Firefox) and
// Microsoft (Edge). Anything else is refused, so a subscription can't make
// the control plane send requests elsewhere; the network policy allows only
// these too.
var Hosts = []string{"web.push.apple.com", "fcm.googleapis.com", "updates.push.services.mozilla.com", "notify.windows.com"}

// ErrGone: the push service no longer knows the subscription (404 or 410);
// the caller deletes it.
var ErrGone = errors.New("push subscription gone")

// ValidEndpoint reports whether an endpoint is an https URL on one of Hosts
// (or a subdomain of one), on the default port (red-team 2026-12-20: the
// network policy allows only 443 there; this says so too).
func ValidEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || len(endpoint) > 2048 || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, ok := range Hosts {
		if h == ok || strings.HasSuffix(h, "."+ok) {
			return true
		}
	}
	return false
}

// Sender signs and sends notices.
type Sender struct {
	key     *ecdsa.PrivateKey
	Subject string // the VAPID "sub": how a push service can reach the sender (an https URL or mailto:)
	Client  *http.Client
	Now     func() time.Time
}

// LoadKey reads a P-256 private key in PEM (PKCS #8 or SEC 1).
func LoadKey(pemBytes []byte) (*ecdsa.PrivateKey, error) {
	blk, _ := pem.Decode(pemBytes)
	if blk == nil {
		return nil, errors.New("push key: no PEM block")
	}
	var k any
	var err error
	if blk.Type == "EC PRIVATE KEY" {
		k, err = x509.ParseECPrivateKey(blk.Bytes)
	} else {
		k, err = x509.ParsePKCS8PrivateKey(blk.Bytes)
	}
	if err != nil {
		return nil, fmt.Errorf("push key: %w", err)
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok || ek.Curve != elliptic.P256() {
		return nil, errors.New("push key: not a P-256 key")
	}
	return ek, nil
}

// New makes a sender for key, identifying itself as subject.
func New(key *ecdsa.PrivateKey, subject string) *Sender {
	// No redirects: a push service answers a notice itself, and a redirect
	// would take a request (with the VAPID token) off the checked endpoint.
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Sender{key: key, Subject: subject, Client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect}, Now: time.Now}
}

// PublicKey is the application server key a browser subscribes with: the
// uncompressed P-256 point, base64url without padding.
func (s *Sender) PublicKey() string {
	pub, _ := s.key.PublicKey.ECDH()
	return b64.EncodeToString(pub.Bytes())
}

// token is the VAPID JWT for an endpoint's origin, valid 12 hours.
func (s *Sender) token(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	head := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, _ := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": s.Now().Add(12 * time.Hour).Unix(), "sub": s.Subject})
	signing := head + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	r, sg, err := ecdsa.Sign(rand.Reader, s.key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	sg.FillBytes(sig[32:])
	return signing + "." + b64.EncodeToString(sig), nil
}

// Send delivers one content-free notice to endpoint. urgency is "normal" or
// "high"; topic, if set, lets a newer notice replace an undelivered one.
func (s *Sender) Send(ctx context.Context, endpoint, urgency, topic string) error {
	if !ValidEndpoint(endpoint) {
		return fmt.Errorf("push: endpoint not on an allowed push service")
	}
	tok, err := s.token(endpoint)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "vapid t="+tok+", k="+s.PublicKey())
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", urgency)
	if topic != "" {
		req.Header.Set("Topic", topic)
	}
	req.ContentLength = 0
	resp, err := s.Client.Do(req)
	if err != nil {
		return fmt.Errorf("push: %w", err)
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == 404 || resp.StatusCode == 410:
		return ErrGone
	case resp.StatusCode >= 300:
		return fmt.Errorf("push: %s answered %d", req.URL.Host, resp.StatusCode)
	}
	return nil
}

// verify checks a token's signature; for tests.
func verify(pub *ecdsa.PublicKey, tok string) bool {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}
