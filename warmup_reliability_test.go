//go:build !windows

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestWarmupCorrectsSavedTimerAndDoesNotReplay(t *testing.T) {
	dir := provisionWarmupState(t)
	l, err := openWarmupLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if l != nil {
			l.close()
		}
	}()
	cfg := config{WarmupEnabled: true, WarmupModel: "gpt-test", MaxAge: 5 * time.Minute}
	e := newEngine(nil, nil, cfg)
	w := &warmupWorker{ledger: l}
	start := time.Unix(2_000_000_000, 0)
	end := start.Add(3 * time.Hour)
	last := start.Add(-time.Minute)
	old := start.Add(-24 * time.Hour)
	ws := "synthetic-account"
	key := warmupMemberKey(ws, "test-user")
	for k, at := range map[string]time.Time{key: last, warmupWorkspaceKey(ws): old} {
		if ok, err := l.claim(k, at, at, false); !ok || err != nil {
			t.Fatalf("seed attempt: %t %v", ok, err)
		}
	}
	if err := l.writeCycles(map[string]warmupCycleRecord{key: {ActiveEnd: end.Unix(), ActiveRead: start.Unix()}}); err != nil {
		t.Fatal(err)
	}
	now := start
	e.now = func() time.Time { return now }
	observe := func(at, reset time.Time, used float64) {
		t.Helper()
		now = at
		q := warmupSnapshot(at, reset, used)
		s := e.states["a.json"]
		s.Index, s.Stamp, s.Snapshot = "a", "stable", &q
		s.observeWarmupWithLedger(q, at, cfg, l)
		e.states["a.json"] = s
		if err := w.saveCycles(e); err != nil {
			t.Fatal(err)
		}
	}
	reload := func() {
		t.Helper()
		l.close()
		l, err = openWarmupLedger(dir)
		if err != nil {
			t.Fatal(err)
		}
		w.ledger = l
		clear(e.states)
	}
	idle := func(at time.Time) { observe(at, at.Add(warmupWindow), 0) }
	noCandidate := func() {
		t.Helper()
		if len(e.warmupCandidates()) != 0 {
			t.Fatal("candidate without two fresh idle reads")
		}
	}
	get := func(at time.Time) warmupCandidate {
		t.Helper()
		cs := e.warmupCandidates()
		if len(cs) != 1 || !cs[0].corrected || !cs[0].cycle.Equal(at) {
			t.Fatalf("wanted one corrected candidate at %v, got %+v", at, cs)
		}
		return cs[0]
	}
	observe(start.Add(time.Minute), end, 0)
	observe(start.Add(2*time.Minute), end, 0)
	noCandidate() // A fixed zero-use timer is still running.
	idle(start.Add(3 * time.Minute))
	noCandidate()
	corrected := start.Add(4 * time.Minute)
	idle(corrected)
	get(corrected)
	reload()
	idle(start.Add(5 * time.Minute))
	noCandidate() // Saved correction is not itself current idle proof.
	idle(start.Add(6 * time.Minute))
	c := get(corrected)
	if sent, noRetry, hold, _, err := l.reserveDispatch(c, ws, now); !sent || !noRetry || hold || err != nil {
		t.Fatalf("correction blocked: %t %t %t %v", sent, noRetry, hold, err)
	}
	reload()
	idle(start.Add(7 * time.Minute))
	idle(start.Add(8 * time.Minute))
	c = get(corrected)
	if claim, _, _, _, err := l.reserveDispatch(c, ws, now); claim || err != nil {
		t.Fatalf("corrected episode replayed: %t %v", claim, err)
	}
}

func TestWarmupUsesShortQuietGapAndReturnsUnsentSlot(t *testing.T) {
	var pings atomic.Int32
	busy := atomic.Bool{}
	busy.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case warmupAuthFiles:
			io.WriteString(w, `{"files":[{"name":"a.json","auth_index":"a","provider":"codex","account_type":"oauth","disabled":false,"unavailable":false,"runtime_only":false,"status":"active","cooldowns":[]}]}`)
		case warmupAuthFiles + "/models":
			io.WriteString(w, `{"models":[{"id":"gpt-test"}]}`)
		case warmupInFlight:
			if busy.Load() {
				io.WriteString(w, `{"in_flight":1}`)
			} else {
				io.WriteString(w, `{"in_flight":0}`)
			}
		case "/probe":
			pings.Add(1)
			io.WriteString(w, "data: {\"type\":\"response.completed\"}\n\n")
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := config{WarmupEnabled: true, WarmupEndpoint: server.URL, WarmupDirectory: provisionWarmupState(t), WarmupModel: "gpt-test", RequestTimeout: time.Second, MaxAge: 5 * time.Minute}
	e := newEngine(testWarmupHost("synthetic-account"), nil, cfg)
	now := time.Unix(2_000_000_000, 0)
	base := now
	e.now = func() time.Time { return now }
	q := warmupSnapshot(now, now.Add(warmupWindow), 0)
	mark := now.Add(-time.Minute)
	e.states["a.json"] = accountState{Index: "a", Stamp: "stable", Snapshot: &q, NextRefresh: now.Add(time.Minute), WarmupCycle: mark, WarmupFirstReady: mark, WarmupWindow: warmupWindowState{key: q.warmupAccountKey, idleSince: mark, idlePairStart: mark}}
	w, err := openWarmupWorker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.ledger.close()
	defer w.cpa.client.CloseIdleConnections()
	w.probe.endpoint = server.URL + "/probe"
	c := e.warmupCandidates()[0]
	w.process(context.Background(), e, c)
	if got := e.states[c.id]; got.WarmupStatus != "traffic_in_flight" || got.WarmupRetryAt.Sub(now) != warmupSendGap || pings.Load() != 0 {
		t.Fatalf("wrong busy deferral: %s %v", got.WarmupStatus, got.WarmupRetryAt)
	}
	if claims, err := w.ledger.read(); err != nil || len(claims) != 0 {
		t.Fatalf("busy period consumed a slot: %v %v", claims, err)
	}
	busy.Store(false)
	now = base.Add(warmupSendGap)
	if taken, usable := w.process(context.Background(), e, e.warmupCandidates()[0]); !taken || !usable || pings.Load() != 1 {
		t.Fatal("missed quiet gap")
	}
	if !e.states[c.id].NextRefresh.IsZero() || len(e.quotaWake) != 1 {
		t.Fatal("completed reply did not request a quota check")
	}
	for i := 1; i <= 3; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		q := warmupSnapshot(at, at.Add(warmupWindow), 0)
		s := e.states[c.id]
		s.Snapshot = &q
		s.observeWarmupWithLedger(q, at, cfg, w.ledger)
		e.states[c.id] = s
		for _, c := range e.warmupCandidates() {
			w.process(context.Background(), e, c)
		}
	}
	if pings.Load() != 1 || len(w.ledger.retries) != 0 {
		t.Fatal("delayed quota after a reply caused another request")
	}
}

func TestWarmupUnsentDispatchRestoresClaimAndRetry(t *testing.T) {
	dir := provisionWarmupState(t)
	l, err := openWarmupLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if l != nil {
			l.close()
		}
	}()
	now := time.Unix(2_000_000_000, 0)
	ws := "shared-team"
	key := warmupMemberKey(ws, "new")
	c := warmupCandidate{key: key, cycle: now.Add(-time.Minute)}
	ok, _, _, undo, err := l.reserveDispatch(c, ws, now)
	if !ok || err != nil {
		t.Fatalf("reserve: %t %v", ok, err)
	}
	if err := undo(); err != nil {
		t.Fatal(err)
	}
	l.close()
	l, err = openWarmupLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if l.cycleRecord(key).CatchUpUsed {
		t.Fatal("unsent reservation consumed catch-up")
	}
	if ok, _, _, _, err := l.reserveDispatch(c, ws, now); !ok || err != nil {
		t.Fatalf("slot was lost across reload: %t %v", ok, err)
	}
	if err := l.recordUncertain(key, c.cycle, now); err != nil {
		t.Fatal(err)
	}
	c.retry = true
	if ok, _, _, undo, err := l.reserveDispatch(c, ws, now.Add(warmupRetryDelay)); !ok || err != nil {
		t.Fatalf("retry unavailable: %t %v", ok, err)
	} else if err := undo(); err != nil {
		t.Fatal(err)
	}
	l.close()
	l, err = openWarmupLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !l.retries[key].AttemptedAt.Equal(now) || l.retries[key].Closed {
		t.Fatal("known unsent retry was lost")
	}
}
