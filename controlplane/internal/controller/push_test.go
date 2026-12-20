package controller

import (
	"testing"
	"time"
)

// ADR-0023 §6: each thing is announced once; turning notices on doesn't
// announce the past; a build stopped for the owner needs them, one that
// ended is news.
func TestPushItemsOnce(t *testing.T) {
	cfg := shortLease
	cfg.MaxHeavyRunning = 4
	c, clk, _ := newCtrl(t, cfg)
	refuse := func(id string) {
		t.Helper()
		_ = c.Submit(bg, ownerBuild(id))
		clk.add(time.Hour)
		_, _ = c.Tick(bg, admitAll)
		if err := c.StartFailed(bg, id, "pod: create pod: status 422: denied"); err != nil {
			t.Fatal(err)
		}
	}
	refuse("old") // stopped before notices were turned on
	items, _ := c.PushItems(bg)
	if fresh, err := c.TakeNewPushItems(bg, items); err != nil || len(items) != 1 || len(fresh) != 0 {
		t.Fatalf("the first take announced the past: %v %v %v", items, fresh, err)
	}
	// A build refused at start waits for the owner: news, and it needs them.
	refuse("b1")
	items, _ = c.PushItems(bg)
	fresh, _ := c.TakeNewPushItems(bg, items)
	if len(fresh) != 1 || !fresh[0].Needs {
		t.Fatalf("stopped build: %+v", fresh)
	}
	if fresh, _ = c.TakeNewPushItems(bg, items); len(fresh) != 0 {
		t.Fatalf("announced twice: %+v", fresh)
	}
	// Subscriptions.
	_ = c.SavePushSubscription(bg, "https://fcm.googleapis.com/fcm/send/x", "Android (app)")
	_ = c.SavePushSubscription(bg, "https://fcm.googleapis.com/fcm/send/x", "Android (app)")
	if subs, _ := c.PushSubscriptions(bg); len(subs) != 1 {
		t.Fatalf("subscriptions: %v", subs)
	}
	_ = c.DeletePushSubscription(bg, "https://fcm.googleapis.com/fcm/send/x")
	if subs, _ := c.PushSubscriptions(bg); len(subs) != 0 {
		t.Fatalf("after delete: %v", subs)
	}
}

// With nothing pending at the first take, the next new thing is still news.
func TestPushFirstTakeEmpty(t *testing.T) {
	c, clk, _ := newCtrl(t, shortLease)
	if fresh, _ := c.TakeNewPushItems(bg, nil); len(fresh) != 0 {
		t.Fatal(fresh)
	}
	_ = c.Submit(bg, ownerBuild("b1"))
	clk.add(time.Hour)
	_, _ = c.Tick(bg, admitAll)
	_ = c.StartFailed(bg, "b1", "pod: create pod: status 422: denied")
	items, _ := c.PushItems(bg)
	if fresh, _ := c.TakeNewPushItems(bg, items); len(fresh) != 1 {
		t.Fatalf("missed: %+v", fresh)
	}
}

// A message the owner sends while a conversation's turn runs isn't left
// unanswered: the turn didn't see it, so another one starts (2026-12-20).
func TestOwnerMessageDuringTheTurnStartsAnother(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{})
	_ = c.Submit(bg, ownerConversation("talk"))
	f := startOne(t, c, "talk", "turn-1")
	clk.add(time.Second)
	if _, err := c.OwnerMessage(bg, "talk", "jase", []byte(`{"text":"2. public hostname"}`), DefaultHistoryLimits); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(bg, f, Blocked, "worker: needs_owner"); err != nil {
		t.Fatal(err)
	}
	if a := get(t, c, "talk"); a.State != "queued" || a.Reason != "the owner wrote during the turn" {
		t.Fatalf("%s %q", a.State, a.Reason)
	}
	// The next turn sees it; with nothing new it waits for the owner.
	clk.add(time.Second)
	f2 := startOne(t, c, "talk", "turn-2")
	if err := c.Finish(bg, f2, Blocked, "worker: needs_owner"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "talk", Blocked)
}

// The owner's reply starts the turn after a short pause, so a burst of
// messages is read in one turn (2026-12-20).
func TestReplyPause(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{ReplyPause: 3 * time.Second})
	_ = c.Submit(bg, ownerConversation("talk"))
	f := startOne(t, c, "talk", "turn-1")
	_ = c.Finish(bg, f, Blocked, "worker: needs_owner")
	clk.add(time.Second)
	_, _ = c.OwnerMessage(bg, "talk", "jase", []byte(`{"text":"1. yes"}`), DefaultHistoryLimits)
	_, _ = c.Tick(bg, admitAll)
	want(t, c, "talk", Queued) // not yet
	clk.add(time.Second)
	_, _ = c.OwnerMessage(bg, "talk", "jase", []byte(`{"text":"2. public hostname"}`), DefaultHistoryLimits)
	clk.add(3 * time.Second)
	_, _ = c.Tick(bg, admitAll)
	want(t, c, "talk", Admitted)
}
