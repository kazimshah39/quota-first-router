//go:build !windows

package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestWarmupRetryWaitsForNewEvidenceAfterRestartAndNeverSendsThird(t *testing.T) {
	dir := provisionWarmupState(t)
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case warmupAuthFiles:
			io.WriteString(w, `{"files":[{"name":"a.json","auth_index":"a","provider":"codex","account_type":"oauth","disabled":false,"unavailable":false,"runtime_only":false,"status":"active","cooldowns":[]}]}`)
		case warmupAuthFiles + "/models":
			io.WriteString(w, `{"models":[{"id":"gpt-test"}]}`)
		case warmupInFlight:
			io.WriteString(w, `{"in_flight":0}`)
		case "/probe":
			n := calls.Add(1)
			if n == 2 {
				raw, err := os.ReadFile(filepath.Join(dir, warmupRetryFile))
				if err != nil || !bytes.Contains(raw, []byte(`"closed":true`)) {
					t.Error("retry sent before durable claim")
				}
			}
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(404)
		}
	}))
	defer host.Close()
	cfg := config{WarmupEnabled: true, WarmupEndpoint: host.URL, WarmupDirectory: dir, WarmupModel: "gpt-test", RequestTimeout: time.Second, MaxAge: 5 * time.Minute}
	start := time.Unix(2_000_000_000, 0)
	now := start
	newTestEngine := func() *engine {
		e := newEngine(testWarmupHost("synthetic-account"), nil, cfg)
		e.now = func() time.Time { return now }
		return e
	}
	open := func() *warmupWorker {
		w, err := openWarmupWorker(cfg)
		if err != nil {
			t.Fatal(err)
		}
		w.probe.endpoint = host.URL + "/probe"
		return w
	}
	closeWorker := func(w *warmupWorker) { w.ledger.close(); w.cpa.client.CloseIdleConnections() }
	load := func(e *engine, at time.Duration, end time.Time, used float64) {
		now = start.Add(at)
		snap := warmupSnapshot(now, end, used)
		s := e.states["a.json"]
		s.Index, s.Stamp, s.Snapshot = "a", "original", &snap
		s.observeWarmup(snap, now, cfg)
		e.states["a.json"] = s
	}
	e, w := newTestEngine(), open()
	load(e, 0, start.Add(warmupWindow), 0)
	s := e.states["a.json"]
	s.WarmupCycle = start.Add(-time.Minute)
	s.WarmupWindow.idlePairStart = start
	e.states["a.json"] = s
	if sent, ok := w.process(context.Background(), e, e.warmupCandidates()[0]); !sent || !ok || calls.Load() != 1 {
		t.Fatal("first uncertain request not sent")
	}
	closeWorker(w)
	e, w = newTestEngine(), open()
	defer func() { closeWorker(w) }()
	assertCandidates := func(want int) []warmupCandidate {
		t.Helper()
		c, err := w.retryCandidates(e)
		if err != nil || len(c) != want {
			t.Fatalf("got %v candidates, err=%v; want %d", c, err, want)
		}
		return c
	}
	for _, elapsed := range []time.Duration{8 * time.Minute, 9 * time.Minute, 10 * time.Minute} {
		load(e, elapsed, start.Add(elapsed+warmupWindow), 0)
		assertCandidates(0)
	}
	load(e, 11*time.Minute, start.Add(11*time.Minute+warmupWindow), 0)
	c := assertCandidates(1)[0]
	duplicate := e.states["a.json"]
	e.states["duplicate.json"] = duplicate
	assertCandidates(0)
	if w.stillReady(e, c, true) {
		t.Fatal("duplicate identity did not block retry")
	}
	delete(e.states, "duplicate.json")
	if sent, ok := w.process(context.Background(), e, c); !sent || !ok || calls.Load() != 2 {
		t.Fatal("single retry not sent")
	}
	closeWorker(w)
	e, w = newTestEngine(), open()
	load(e, 12*time.Minute, start.Add(12*time.Minute+warmupWindow), 0)
	load(e, 13*time.Minute, start.Add(13*time.Minute+warmupWindow), 0)
	assertCandidates(0)
	if sent, _ := w.process(context.Background(), e, c); sent || calls.Load() != 2 {
		t.Fatal("retry repeated after restart")
	}
}

func TestWarmupRetryRejectsUnsafeEvidence(t *testing.T) {
	start := time.Unix(2_000_000_000, 0)
	now := start.Add(12 * time.Minute)
	cfg := config{WarmupModel: "gpt-test", MaxAge: 5 * time.Minute}
	snap := warmupSnapshot(now, now.Add(warmupWindow), 0)
	key := snap.warmupAccountKey
	record := warmupRetryRecord{Cycle: start.Unix(), AttemptedAt: start}
	for _, tt := range []struct {
		name   string
		change func(*accountState, *warmupRetryRecord)
	}{
		{"active since attempt", func(s *accountState, _ *warmupRetryRecord) { s.WarmupWindow.activeRead = start.Add(time.Minute) }},
		{"quota error", func(s *accountState, _ *warmupRetryRecord) { s.LastError = "quota_http_503" }},
		{"stale", func(s *accountState, _ *warmupRetryRecord) { s.Snapshot.ReadAt = now.Add(-3 * time.Minute) }},
		{"spent five-hour quota", func(s *accountState, _ *warmupRetryRecord) { s.Snapshot.FiveHour.Utilization = ptrFloat(100) }},
		{"weekly exhausted", func(s *accountState, _ *warmupRetryRecord) { s.Snapshot.Weekly.Utilization = ptrFloat(100) }},
		{"wrong account", func(s *accountState, _ *warmupRetryRecord) { s.Snapshot.warmupAccountKey = "changed" }},
		{"no two-sample proof", func(s *accountState, _ *warmupRetryRecord) { s.WarmupWindow.breakIdleEvidence() }},
		{"retry already closed", func(_ *accountState, r *warmupRetryRecord) { r.Closed = true }},
		{"expired", func(_ *accountState, r *warmupRetryRecord) { r.AttemptedAt = start.Add(-warmupRetryExpires) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sample := warmupSnapshot(now, now.Add(warmupWindow), 0)
			s := accountState{Snapshot: &sample, WarmupWindow: warmupWindowState{idlePairStart: now.Add(-time.Minute)}}
			r := record
			if !s.warmupRetryReady(key, r, now, cfg) {
				t.Fatal("valid fixture rejected")
			}
			tt.change(&s, &r)
			if s.warmupRetryReady(key, r, now, cfg) {
				t.Fatal("unsafe retry allowed")
			}
		})
	}
}
