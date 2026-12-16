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
		case warmupPriorityPath:
			testWarmupHandoff(t, w, r, false)
		case "/probe":
			n := calls.Add(1)
			if n == 2 {
				raw, err := os.ReadFile(filepath.Join(dir, warmupLedgerFile))
				if err != nil || bytes.Contains(raw, []byte(`"retry_pending":true`)) || !bytes.Contains(raw, []byte(`"claim":`)) {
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
	load(e, -time.Minute, start.Add(warmupWindow-time.Minute), 0)
	load(e, 0, start.Add(warmupWindow), 0)
	if sent, ok := w.process(context.Background(), e, w.candidates(e)[0]); !sent || !ok || calls.Load() != 1 {
		t.Fatal("first uncertain request not sent")
	}
	closeWorker(w)
	e, w = newTestEngine(), open()
	defer func() { closeWorker(w) }()
	assertCandidates := func(want int) []warmupCandidate {
		t.Helper()
		c := w.candidates(e)
		if len(c) != want {
			t.Fatalf("got %v candidates, want %d", c, want)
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
	if w.stillReady(e, c) {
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
	first := start.Add(warmupRetryDelay)
	r := warmupRecord{Claim: start.Unix(), AttemptedAt: start.Unix(), RetryPending: true}
	if !r.retryReady(first, first.Add(time.Minute)) || r.retryReady(first.Add(-time.Second), first.Add(time.Minute)) || r.retryReady(first, start.Add(warmupRetryExpires)) {
		t.Fatal("invalid retry interval")
	}
	r.RetryPending = false
	if r.retryReady(first, first.Add(time.Minute)) {
		t.Fatal("reopened closed slot")
	}
}
