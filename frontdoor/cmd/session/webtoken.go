// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
)

// The signing half of tools/internal/webtoken (milestone 3), which this
// module can't import: the token web-search and web-read take. Its own key
// (web-token-key), not the work token's: the web brokers handle content
// from the internet, and whatever can check a work token can also make one.
// A test here pins a token made by that package.
type webClaims = workClaims // the same fields: session, project, item, profile, exp

// webProfiles: the profiles whose sessions reach the web brokers, and so
// get a web token at each attach.
var webProfiles = map[string]bool{"research": true}

func signWebToken(key []byte, c webClaims) (string, error) {
	if len(key) < 32 {
		return "", errors.New("web-token key shorter than 32 bytes")
	}
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	p := base64.RawURLEncoding.EncodeToString(body)
	m := hmac.New(sha256.New, key)
	m.Write([]byte("familiar-webtoken-v1\x00"))
	m.Write([]byte(p))
	return "x1." + p + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil)), nil
}
