// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func near(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }

// A6: identities, budget races, settlement, incomplete usage, cancellation
// during a stream, revocation and restarts, across the real binaries.
func TestControlPlaneAndGateTogether(t *testing.T) {
	s := newStack(t)
	worker, broker := s.assignment("e2e-a", 1)

	t.Run("allowed call is reserved and settled at its real cost", func(t *testing.T) {
		if code, body := s.model(broker, "hello"); code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		// 1000 in × $4/M + 500 out × $20/M = $0.014
		deadline := time.Now().Add(5 * time.Second)
		for !near(s.spent("e2e-a"), 0.014) && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		if got := s.spent("e2e-a"); !near(got, 0.014) {
			t.Fatalf("assignment spent %v, want 0.014", got)
		}
	})

	t.Run("forged and wrong-audience identities are refused", func(t *testing.T) {
		for name, tok := range map[string]string{"none": "", "forged": "e1.forged.token", "worker-API token": worker} {
			if code, _ := s.model(tok, "hello"); code != 401 && code != 403 {
				t.Errorf("%s: %d", name, code)
			}
		}
	})

	t.Run("incomplete usage is charged conservatively", func(t *testing.T) {
		before := s.spent("e2e-a")
		s.model(broker, "CUT please")
		var last map[string]any
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			a := s.gateAudit()
			if last = a[len(a)-1]; last["error"] != nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		reserved := last["reserved_usd"].(float64)
		time.Sleep(300 * time.Millisecond)
		if last["charged_reservation"] != true || !near(s.spent("e2e-a")-before, reserved) {
			t.Fatalf("audit %v; assignment charged %v, reservation %v", last, s.spent("e2e-a")-before, reserved)
		}
	})

	// One heavy execution at a time (design §6.1): each scenario frees the slot.
	s.ownerDo("POST", "/api/assignments/e2e-a/cancel", "{}")

	t.Run("cancelling the assignment cuts a running stream", func(t *testing.T) {
		_, b2 := s.assignment("e2e-b", 1)
		done := make(chan int)
		go func() { code, _ := s.model(b2, "SLOW stream"); done <- code }()
		time.Sleep(500 * time.Millisecond)
		if code, _ := s.ownerDo("POST", "/api/assignments/e2e-b/cancel", "{}"); code != 200 {
			t.Fatal("cancel", code)
		}
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Fatal("stream still running 8 s after the cancel")
		}
		a := s.gateAudit()
		last := a[len(a)-1]
		if last["error"] != "execution_revoked" {
			t.Fatalf("last audit %v", last)
		}
		// No final usage: the assignment keeps the full reservation (IR-04).
		time.Sleep(300 * time.Millisecond)
		if got, want := s.spent("e2e-b"), last["reserved_usd"].(float64); !near(got, want) {
			t.Fatalf("cancelled stream charged %v, reservation %v", got, want)
		}
		// And the cancelled execution's token can't start anything new.
		if code, _ := s.model(b2, "hello"); code != 403 {
			t.Fatalf("revoked execution called the model: %d", code)
		}
	})

	t.Run("concurrent requests can't overrun the budget", func(t *testing.T) {
		defer s.ownerDo("POST", "/api/assignments/e2e-c/cancel", "{}")
		// Reservation for max_tokens 1000 is ~$0.02+; a $0.05 budget fits two.
		_, b3 := s.assignment("e2e-c", 0.05)
		var wg sync.WaitGroup
		var mu sync.Mutex
		ok := 0
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if code, _ := s.model(b3, "hello"); code == 200 {
					mu.Lock()
					ok++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		time.Sleep(300 * time.Millisecond)
		if spent := s.spent("e2e-c"); spent > 0.05+1e-9 || ok == 0 || ok == 12 {
			t.Fatalf("%d of 12 allowed, spent %v of 0.05", ok, spent)
		}
		t.Logf("%d of 12 concurrent calls fit the budget", ok)
	})

	_, b5 := s.assignment("e2e-e", 1)

	t.Run("control plane down: running streams are cut, new calls refused; back up: works again", func(t *testing.T) {
		done := make(chan struct{})
		go func() { s.model(b5, "SLOW stream"); close(done) }()
		time.Sleep(500 * time.Millisecond)
		s.cp.stop()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Fatal("stream kept running with the control plane down")
		}
		a := s.gateAudit()
		if last := a[len(a)-1]; last["error"] != "execution_revoked" || !strings.HasPrefix(fmt.Sprint(last["detail"]), "liveness check failed") {
			t.Fatalf("last audit %v", last)
		}
		if code, body := s.model(b5, "hello"); code != 503 || !strings.Contains(body, "authorization unavailable") {
			t.Fatalf("with the control plane down: %d %s", code, body)
		}
		s.cp = start(s.t, "familiar-control", s.cpArgs...) // the stack outlives this subtest
		waitHTTP(t, s.cpHealth+"/livez")
		if code, body := s.model(b5, "hello"); code != 200 {
			t.Fatalf("after restart: %d %s", code, body)
		}
		s.ownerDo("POST", "/api/assignments/e2e-e/cancel", "{}")
	})

	t.Run("gate restart mid-stream: the control plane keeps the reservation charged", func(t *testing.T) {
		defer func() {
			if t.Failed() {
				t.Logf("control plane output:\n%s", s.cp.out.String())
			}
		}()
		_, b4 := s.assignment("e2e-d", 1)
		go s.model(b4, "SLOW stream")
		time.Sleep(700 * time.Millisecond)
		held := s.spent("e2e-d")
		if held <= 0 {
			t.Fatal("no reservation held while the stream runs")
		}
		args := s.gate.cmd.Args[1:]
		s.gate.stop()
		s.gate = start(s.t, "model-gate", args...)
		waitHTTP(t, s.gateURL+"/")
		if !strings.Contains(s.gate.out.String(), "charged leftover reservations") {
			t.Fatalf("gate didn't charge its leftover reservation: %s", s.gate.out.String())
		}
		if got := s.spent("e2e-d"); !near(got, held) {
			t.Fatalf("control plane released the reservation (%v → %v)", held, got)
		}
	})
}
