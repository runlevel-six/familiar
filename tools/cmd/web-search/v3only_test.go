// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// A v3 instance starts with none of v2's secrets and serves only the v3
// listener; without a decide URL it refuses to start.
func TestV3OnlyMode(t *testing.T) {
	if os.Getenv("RUN_MAIN_V3ONLY") == "1" {
		main()
		return
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, []byte("v3-broker-key-0123456789abcdef0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	v3, v2, owner, metrics := freeAddr(t), freeAddr(t), freeAddr(t), freeAddr(t)
	env := append(os.Environ(), "RUN_MAIN_V3ONLY=1", "V3_ONLY=true", "V3_BROKER_KEY_FILE="+keyFile,
		"V3_LISTEN="+v3, "LISTEN="+v2, "OWNER_LISTEN="+owner, "METRICS_LISTEN="+metrics,
		"WEB_TOKEN_KEY_FILE="+filepath.Join(dir, "missing"), "OWNER_TOKEN_FILE="+filepath.Join(dir, "missing"),
		"APPROVALS_FILE="+filepath.Join(dir, "missing"))

	bad := exec.Command(os.Args[0], "-test.run=^TestV3OnlyMode$")
	bad.Env = env
	if err := bad.Run(); err == nil {
		t.Fatal("started without V3_DECIDE_URL")
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestV3OnlyMode$")
	cmd.Env = append(env, "V3_DECIDE_URL=http://127.0.0.1:1/b/decide")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	up := false
	for i := 0; i < 100 && !up; i++ {
		if resp, err := http.Get("http://" + v3 + "/"); err == nil {
			resp.Body.Close()
			up = true
		} else {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if !up {
		t.Fatal("v3 listener not up")
	}
	for name, addr := range map[string]string{"v2 MCP": v2, "owner": owner} {
		if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
			c.Close()
			t.Errorf("%s listener is open in v3-only mode", name)
		}
	}
}
