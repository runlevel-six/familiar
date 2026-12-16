// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

const gateKey = "gate-key-0123456789abcdef"

func spendEnv(t *testing.T, budget string) (*env, string) {
	e := brokerEnv(t)
	bs, _ := NewBrokerSet([]Broker{
		{Name: "model-gate", TokenSHA256: hashKey(gateKey), Actions: []string{"model.invoke"}},
		{Name: "forge", TokenSHA256: hashKey(forgeKey), Actions: []string{"forge.*", "model.invoke"}},
	})
	e.svc.Brokers = bs
	body := strings.NewReplacer(`"budget_usd":2`, `"budget_usd":`+budget, `"context_class":"internal-shareable"`, `"context_class":"internal-private"`).Replace(convo)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	return e, e.startTemplate(t, "talk-1", "tmpl-reasoning")
}

func modelCall(tok, op string, usd float64) map[string]any {
	return call(tok, op, "model.invoke", map[string]any{"id": "model:m"}, "destination_id", "frontier-api", "reserve_usd", usd)
}

func (e *env) post(t *testing.T, key, path, body string) int {
	t.Helper()
	code, _ := e.do(e.svc.BrokerHandler(), req{"POST", path, body, map[string]string{"Authorization": "Bearer " + key}})
	return code
}

func spent(t *testing.T, e *env) float64 {
	a, err := e.svc.Ctl.Get(context.Background(), "talk-1")
	if err != nil {
		t.Fatal(err)
	}
	return a.SpentUSD
}

func TestSpendReservations(t *testing.T) {
	e, tok := spendEnv(t, "1")
	if _, d := e.decide(t, gateKey, modelCall(tok, "op-1", 0.4)); d.Outcome != policy.Allow {
		t.Fatalf("%+v", d)
	}
	if s := spent(t, e); s != 0.4 {
		t.Fatalf("spent %v after a 0.4 reservation", s)
	}
	// The same operation again: refused, no second reservation (IR-05).
	e.decide(t, gateKey, modelCall(tok, "op-1", 0.4))
	if s := spent(t, e); s != 0.4 {
		t.Fatalf("retry reserved twice: %v", s)
	}
	// Settle: only the reserving broker, once; the real cost replaces the reservation.
	if c := e.post(t, forgeKey, "/b/settle", `{"operation_id":"op-1","charged_usd":0.01}`); c != 409 {
		t.Fatalf("another broker settled: %d", c)
	}
	if c := e.post(t, gateKey, "/b/settle", `{"operation_id":"op-1","charged_usd":0.1}`); c != 200 {
		t.Fatalf("settle %d", c)
	}
	if c := e.post(t, gateKey, "/b/settle", `{"operation_id":"op-1","charged_usd":0.0}`); c != 409 {
		t.Fatalf("settled twice: %d", c)
	}
	if s := spent(t, e); s < 0.0999 || s > 0.1001 {
		t.Fatalf("spent %v after settling at 0.1", s)
	}
	for name, body := range map[string]string{
		"unknown op":      `{"operation_id":"op-x","charged_usd":0.1}`,
		"negative charge": `{"operation_id":"op-3","charged_usd":-1}`,
	} {
		if c := e.post(t, gateKey, "/b/settle", body); c == 200 {
			t.Errorf("%s accepted", name)
		}
	}
	if c := e.post(t, "wrong-key", "/b/settle", `{"operation_id":"op-1","charged_usd":0}`); c != 401 {
		t.Fatalf("unknown broker settled: %d", c)
	}
	// An overrun is charged (the money is spent) and blocks the next call.
	e.decide(t, gateKey, modelCall(tok, "op-4", 0.5))
	e.post(t, gateKey, "/b/settle", `{"operation_id":"op-4","charged_usd":0.95}`)
	if s := spent(t, e); s < 1.04 {
		t.Fatalf("overrun not charged: %v", s)
	}
	// Doesn't fit: denied, nothing reserved, and the work is parked for the
	// owner (budget_test.go covers the rest).
	before := spent(t, e)
	if _, d := e.decide(t, gateKey, modelCall(tok, "op-5", 0.01)); d.Outcome != policy.Deny || !strings.Contains(d.Reason, "budget") {
		t.Fatalf("budget exceeded but allowed: %+v", d)
	}
	if s := spent(t, e); s != before {
		t.Fatalf("a refused call reserved: %v -> %v", before, s)
	}
	// An unsettled reservation stays charged (conservative).
	if !strings.Contains(e.auditW.String(), `"kind":"spend.settled"`) {
		t.Fatal("settlement not audited")
	}
}

// A6: concurrent reservations can't overrun the budget.
func TestReservationRace(t *testing.T) {
	e, tok := spendEnv(t, "1")
	var mu sync.Mutex
	allowed := 0
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, d := e.decide(t, gateKey, modelCall(tok, fmt.Sprintf("race-%d", i), 0.4))
			if d.Outcome == policy.Allow {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if allowed != 2 || spent(t, e) > 1.0+1e-9 {
		t.Fatalf("%d allowed, spent %v of 1.0", allowed, spent(t, e))
	}
}

func TestLiveForBrokers(t *testing.T) {
	e, tok := spendEnv(t, "1")
	live := func(tok string) bool {
		_, m := e.do(e.svc.BrokerHandler(), req{"POST", "/b/live", `{"execution_token":"` + tok + `"}`, map[string]string{"Authorization": "Bearer " + gateKey}})
		return m["live"] == true
	}
	if !live(tok) {
		t.Fatal("live execution reported dead")
	}
	if live("e1.forged.token") {
		t.Fatal("forged token reported live")
	}
	if c, _ := e.do(e.svc.BrokerHandler(), req{"POST", "/b/live", `{"execution_token":"` + tok + `"}`, nil}); c != 401 {
		t.Fatal("live check without a broker key")
	}
	_, _ = e.svc.Ctl.Cancel(context.Background(), "talk-1", "owner")
	if live(tok) {
		t.Fatal("cancelled execution reported live")
	}
}

// The owner's pages show spend as settled plus held: a reservation for a
// call in progress counts in spent_usd and is also given as held_usd until
// the call settles.
func TestHeldSpendIsReported(t *testing.T) {
	e, tok := spendEnv(t, "1")
	held := func() (float64, float64) {
		a, err := e.svc.Ctl.Get(context.Background(), "talk-1")
		if err != nil {
			t.Fatal(err)
		}
		return a.SpentUSD, a.HeldUSD
	}
	e.decide(t, gateKey, modelCall(tok, "op-1", 0.4))
	e.decide(t, gateKey, modelCall(tok, "op-2", 0.25))
	if s, h := held(); s < 0.6499 || s > 0.6501 || h < 0.6499 || h > 0.6501 {
		t.Fatalf("two calls in progress: spent %v held %v", s, h)
	}
	e.post(t, gateKey, "/b/settle", `{"operation_id":"op-1","charged_usd":0.03}`)
	if s, h := held(); s < 0.2799 || s > 0.2801 || h < 0.2499 || h > 0.2501 {
		t.Fatalf("one settled: spent %v held %v", s, h)
	}
	e.post(t, gateKey, "/b/settle", `{"operation_id":"op-2","charged_usd":0.02}`)
	if s, h := held(); s < 0.0499 || s > 0.0501 || h != 0 {
		t.Fatalf("all settled: spent %v held %v", s, h)
	}
}
