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

func TestWarmupSlidingEvidenceSupersedesSavedTimer(t *testing.T) {
	l, err := openWarmupLedger(provisionWarmupState(t))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	cfg := config{MaxAge: 5 * time.Minute, WarmupModel: "gpt-test"}
	start := time.Unix(2_000_000_000, 0)
	end := start.Add(3 * time.Hour)
	key := warmupMemberKey("synthetic-account", "test-user")
	if err := l.put(key, warmupRecord{ActiveRead: start.Unix(), ActiveEnd: end.Unix()}); err != nil {
		t.Fatal(err)
	}
	var s accountState
	for i := 1; i <= 4; i++ {
		at := start.Add(time.Duration(i) * time.Minute)
		if i > 2 {
			end = at.Add(warmupWindow)
		}
		q := warmupSnapshot(at, end, 0)
		s.Snapshot = &q
		s.observeWarmupWithLedger(q, at, cfg, l)
		if warmupAccountReady(s, at, cfg) != (i == 4) {
			t.Fatalf("wrong eligibility on sample %d", i)
		}
	}
}

func TestWarmupPersistentCheckNotice(t *testing.T) {
	cfg := config{WarmupEnabled: true, MaxAge: 5 * time.Minute, WarmupModel: "gpt-test"}
	e := newEngine(nil, nil, cfg)
	now := testNow
	e.now = func() time.Time { return now }
	observe := func(used float64) warmupCandidate {
		now = now.Add(time.Minute)
		s := e.states["a"]
		q := warmupSnapshot(now, now.Add(warmupWindow), used)
		s.Snapshot = &q
		s.observeWarmup(q, now, cfg)
		e.states["a"] = s
		return warmupCandidate{id: "a", key: q.warmupAccountKey, cycle: s.WarmupCycle}
	}
	observe(0)
	for i := 1; i <= 3; i++ {
		c := observe(0)
		e.deferWarmup(c, "cpa_unavailable")
		if got := e.monitor().Accounts[0].WarmupStatus; (got == "cpa_unavailable") != (i == 3) {
			t.Fatalf("after %d failed checks: %q", i, got)
		}
	}
	c := observe(0)
	if e.monitor().Accounts[0].WarmupStatus != "cpa_unavailable" {
		t.Fatal("routine quota read hid persistent check failure")
	}
	e.deferWarmup(c, "traffic_in_flight")
	e.deferWarmup(observe(0), "cpa_unavailable")
	if e.monitor().Accounts[0].WarmupStatus == "cpa_unavailable" {
		t.Fatal("valid busy reply did not reset consecutive failures")
	}
	observe(1)
	if s := e.states["a"]; s.warmupCheckFailures != 0 || s.WarmupStatus != "" {
		t.Fatal("active timer retained stale check failure")
	}
}

func TestWarmupWaitsForItsAccountAndRequiresHandoff(t *testing.T) {
	var pings atomic.Int32
	var missingHandoff atomic.Bool
	missingHandoff.Store(true)
	busy := atomic.Bool{}
	busy.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case warmupAuthFiles:
			io.WriteString(w, `{"files":[{"name":"a.json","auth_index":"a","provider":"codex","account_type":"oauth","disabled":false,"unavailable":false,"runtime_only":false,"status":"active","cooldowns":[]}]}`)
		case warmupAuthFiles + "/models":
			io.WriteString(w, `{"models":[{"id":"gpt-test"}]}`)
		case warmupPriorityPath:
			if missingHandoff.Load() {
				http.NotFound(w, r)
				return
			}
			testWarmupHandoff(t, w, r, busy.Load())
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
	c := w.candidates(e)[0]
	w.process(context.Background(), e, c)
	if got := e.states[c.id]; got.WarmupStatus != "cpa_unavailable" || pings.Load() != 0 {
		t.Fatal("worker attempted warmup without the host handoff")
	}
	missingHandoff.Store(false)
	now = base.Add(time.Minute)
	q.ReadAt = now
	c.first = base
	state := e.states[c.id]
	state.WarmupWindow.idlePairStart = base
	e.states[c.id] = state
	w.process(context.Background(), e, c)
	if got := e.states[c.id]; got.WarmupStatus != "traffic_in_flight" || got.WarmupRetryAt.Sub(now) != warmupSendGap || pings.Load() != 0 {
		t.Fatalf("wrong busy deferral: %s %v", got.WarmupStatus, got.WarmupRetryAt)
	}
	if claims, err := w.ledger.read(); err != nil || len(claims) != 0 {
		t.Fatalf("busy period consumed a slot: %v %v", claims, err)
	}
	busy.Store(false)
	now = now.Add(warmupSendGap)
	if taken, usable := w.process(context.Background(), e, w.candidates(e)[0]); !taken || !usable || pings.Load() != 1 {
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
		for _, c := range w.candidates(e) {
			w.process(context.Background(), e, c)
		}
	}
	if pings.Load() != 1 || w.ledger.record(c.key).RetryPending {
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
	key := warmupMemberKey("shared-team", "new")
	c := warmupCandidate{key: key, cycle: now.Add(-time.Minute)}
	for _, retry := range []bool{false, true} {
		c.retry = retry
		if retry {
			if err := l.put(key, warmupRecord{Claim: c.cycle.Unix(), AttemptedAt: now.Unix(), RetryPending: true}); err != nil {
				t.Fatal(err)
			}
			c.first = now.Add(warmupRetryDelay)
			now = c.first.Add(time.Minute)
		}
		prior := l.record(key)
		undo, err := l.reserve(c, now)
		if err != nil || undo == nil {
			t.Fatalf("reserve: %v", err)
		}
		if err := undo(); err != nil {
			t.Fatal(err)
		}
		l.close()
		l, err = openWarmupLedger(dir)
		if err != nil {
			t.Fatal(err)
		}
		if l.record(key) != prior {
			t.Fatal("unsent reservation not restored")
		}
	}
}
