// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
)

// The signing half of tools/internal/worktoken, which this module can't
// import. The work-repo broker verifies with that package; a test here pins
// a token made by it, so the two can't drift apart unnoticed.
type workClaims struct {
	Session string `json:"session"`
	Project string `json:"project"`
	Item    string `json:"item"`
	Profile string `json:"profile"`
	Exp     int64  `json:"exp"`
}

func signWorkToken(key []byte, c workClaims) (string, error) {
	if len(key) < 32 {
		return "", errors.New("work-token key shorter than 32 bytes")
	}
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	p := base64.RawURLEncoding.EncodeToString(body)
	m := hmac.New(sha256.New, key)
	m.Write([]byte("familiar-worktoken-v1\x00"))
	m.Write([]byte(p))
	return "w1." + p + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil)), nil
}
