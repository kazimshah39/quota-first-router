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

func TestWarmupTwoCyclesAcrossReloadAndDelayedEligibility(t *testing.T) {
	var calls, busy atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case warmupAuthFiles:
			io.WriteString(w, `{"files":[{"name":"a.json","auth_index":"a","provider":"codex","account_type":"oauth","disabled":false,"unavailable":false,"runtime_only":false,"status":"active","cooldowns":[]}]}`)
		case warmupAuthFiles + "/models":
			io.WriteString(w, `{"models":[{"id":"gpt-test"}]}`)
		case warmupPriorityPath:
			testWarmupHandoff(t, w, r, busy.Load() != 0)
		case "/probe":
			calls.Add(1)
			io.WriteString(w, "data: {\"type\":\"response.completed\"}\n\n")
		default:
			t.Error("unexpected path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	cfg := config{WarmupEnabled: true, WarmupEndpoint: srv.URL, WarmupDirectory: provisionWarmupState(t), WarmupModel: "gpt-test", RequestTimeout: time.Second, MaxAge: 5 * time.Minute}
	first := time.Unix(2_000_000_000, 0)
	now := first
	var w *warmupWorker
	var e *engine
	closeWorker := func() { w.ledger.close(); w.probe.client.CloseIdleConnections(); w.cpa.client.CloseIdleConnections() }
	open := func() {
		var err error
		w, err = openWarmupWorker(cfg)
		if err != nil {
			t.Fatal(err)
		}
		w.probe.endpoint = srv.URL + "/probe"
		e = newEngine(testWarmupHost("synthetic-account"), nil, cfg)
		e.now = func() time.Time { return now }
	}
	open()
	defer closeWorker()
	observe := func(at, end time.Time, use, weekly float64) {
		t.Helper()
		now = at
		q := warmupSnapshot(now, end, use)
		*q.Weekly.Utilization = weekly
		s := e.states["a.json"]
		s.Index, s.Stamp, s.Snapshot = "a", "stable", &q
		s.observeWarmupWithLedger(q, now, cfg, w.ledger)
		e.states["a.json"] = s
		if err := w.saveCycles(e); err != nil {
			t.Fatal(err)
		}
	}
	idle := func(at time.Time, weekly float64) { observe(at, at.Add(warmupWindow), 0, weekly) }
	candidate := func(want time.Time) warmupCandidate {
		t.Helper()
		all := w.candidates(e)
		if len(all) != 1 || !all[0].cycle.Equal(want) || all[0].retry {
			t.Fatalf("expected confirmed five-hour deadline %s; got %+v", want, all)
		}
		return all[0]
	}
	assertNone := func() {
		t.Helper()
		if all := w.candidates(e); len(all) != 0 {
			t.Fatalf("unexpected warmup %+v", all)
		}
	}
	observe(first.Add(-time.Minute), first, 20, 0)
	closeWorker()
	open() // Reload before returning any idle evidence.
	idle(first.Add(time.Minute), 0)
	assertNone()
	idle(first.Add(2*time.Minute), 0)
	c := candidate(first)
	busy.Store(1)
	if _, ok := w.process(context.Background(), e, c); !ok || calls.Load() != 0 || e.states[c.id].WarmupStatus != "traffic_in_flight" {
		t.Fatal("active request was not given priority")
	}
	if entries, err := w.ledger.read(); err != nil || len(entries) != 1 || entries[warmupMemberKey("synthetic-account", "test-user")].Claim != 0 {
		t.Fatal("busy check consumed the cycle")
	}
	busy.Store(0)
	idle(first.Add(3*time.Minute), 0)
	if attempted, ok := w.process(context.Background(), e, candidate(first)); !attempted || !ok || calls.Load() != 1 {
		t.Fatal("did not warm first cycle")
	}
	second := now.Add(warmupWindow)
	observe(now.Add(time.Minute), second, 0, 0)
	observe(now.Add(time.Minute), second, 0, 0) // Tiny response rounded to zero; stable deadline confirms next cycle.
	if e.states[c.id].WarmupStatus != "confirmed" {
		t.Fatal("new fixed deadline not confirmed")
	}
	closeWorker()
	open() // Miss the reset, then wait longer for weekly quota to become usable.
	idle(second.Add(time.Hour), 100)
	idle(now.Add(time.Minute), 100)
	assertNone()
	idle(now.Add(time.Minute), 0)
	assertNone()
	idle(now.Add(time.Minute), 0)
	if attempted, ok := w.process(context.Background(), e, candidate(second)); !attempted || !ok || calls.Load() != 2 {
		t.Fatal("did not warm second cycle after quota recovered")
	}
	closeWorker()
	open()
	idle(second.Add(70*time.Minute), 0)
	idle(now.Add(time.Minute), 0)
	assertNone()
	if calls.Load() != 2 {
		t.Fatal("replayed second cycle after reload")
	}
}
