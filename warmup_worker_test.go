//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func testWarmupHost(account string) *fakeHost {
	raw, _ := json.Marshal(credential{Type: "codex", AccountID: account, AccessToken: testMemberToken(account, "test-user", "fixture-token")})
	return &fakeHost{raw: raw}
}

func TestWarmupWorkerClaimsBeforeSendAndSkipsUncertainReplay(t *testing.T) {
	dir := provisionWarmupState(t)
	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case warmupAuthFiles:
			io.WriteString(w, `{"files":[{"name":"a.json","auth_index":"a","provider":"codex","account_type":"oauth","disabled":false,"unavailable":false,"runtime_only":false,"status":"active","cooldowns":[]},{"name":"copy.json","auth_index":"copy","provider":"codex","account_type":"oauth","disabled":false,"unavailable":false,"runtime_only":false,"status":"active","cooldowns":[]}]}`)
		case warmupAuthFiles + "/models":
			io.WriteString(w, `{"models":[{"id":"gpt-test"}]}`)
		case warmupInFlight:
			io.WriteString(w, `{"in_flight":0}`)
		case "/probe":
			if raw, err := os.ReadFile(filepath.Join(dir, warmupLedgerFile)); err != nil || string(raw) == "{}" {
				t.Error("request preceded durable claim")
			}
			sent.Add(1)
			w.WriteHeader(502)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := config{WarmupEnabled: true, WarmupEndpoint: server.URL, WarmupDirectory: dir, WarmupModel: "gpt-test", RequestTimeout: time.Second, MaxAge: 5 * time.Minute}
	now := time.Unix(2_000_000_000, 0)
	e := newEngine(testWarmupHost("synthetic-account"), nil, cfg)
	e.now = func() time.Time { return now }
	snap := warmupSnapshot(now, now.Add(warmupWindow), 0)
	for _, id := range []string{"a", "copy"} {
		e.states[id+".json"] = accountState{Index: id, Stamp: "same", Snapshot: &snap, WarmupCycle: now.Add(-time.Minute), WarmupFirstReady: now.Add(-time.Minute), WarmupWindow: warmupWindowState{idlePairStart: now.Add(-time.Minute)}}
	}
	copyState := e.states["copy.json"]
	w, err := openWarmupWorker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	candidates := e.warmupCandidates()
	if len(candidates) != 2 || candidates[0].id != "a.json" {
		t.Fatalf("unexpected candidates: %v", candidates)
	}
	w.probe.endpoint = server.URL + "/probe"
	if taken, _ := w.process(context.Background(), e, candidates[0]); taken || sent.Load() != 0 {
		t.Fatal("ambiguous account should not be probed")
	}
	delete(e.states, "copy.json")
	if taken, usable := w.process(context.Background(), e, candidates[0]); !taken || !usable || sent.Load() != 1 || e.states["a.json"].WarmupStatus != "checking" {
		t.Fatal("did not record one uncertain request")
	}
	w.ledger.close()
	w.cpa.client.CloseIdleConnections()
	w, err = openWarmupWorker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.ledger.close()
	defer w.cpa.client.CloseIdleConnections()
	w.probe.endpoint = server.URL + "/probe"
	delete(e.states, "a.json")
	e.states["copy.json"] = copyState
	if taken, usable := w.process(context.Background(), e, candidates[1]); taken || !usable || sent.Load() != 1 || e.states["copy.json"].WarmupStatus != "already_attempted" {
		t.Fatal("replayed account after reload")
	}
	e.listErr = "credential_list_failed"
	if len(e.warmupCandidates()) != 0 || e.warmupStillReady(candidates[0]) {
		t.Fatal("used cached candidate after roster failure")
	}
}

func TestWarmupWeeklyRecoverySendsOnceEvenIfUncertain(t *testing.T) {
	dir := provisionWarmupState(t)
	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case warmupAuthFiles:
			io.WriteString(w, `{"files":[{"name":"a.json","auth_index":"a","provider":"codex","account_type":"oauth","disabled":false,"unavailable":false,"runtime_only":false,"status":"active","cooldowns":[]}]}`)
		case warmupAuthFiles + "/models":
			io.WriteString(w, `{"models":[{"id":"gpt-test"}]}`)
		case warmupInFlight:
			io.WriteString(w, `{"in_flight":0}`)
		case "/probe":
			sent.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	cfg := config{WarmupEnabled: true, WarmupEndpoint: server.URL, WarmupDirectory: dir, WarmupModel: "gpt-test", RequestTimeout: time.Second, MaxAge: 5 * time.Minute}
	boundary := time.Unix(2_000_000_000, 0)
	now := boundary
	e := newEngine(testWarmupHost("synthetic-account"), nil, cfg)
	e.now = func() time.Time { return now }
	apply := func(offset time.Duration, used float64, reset time.Time) {
		now = boundary.Add(offset)
		q := warmupSnapshot(now, now.Add(warmupWindow), 0)
		q.Weekly = quotaWindow{Utilization: &used, ResetsAt: &reset}
		q.weeklyPriorityWindow = &q.Weekly
		s := e.states["a.json"]
		s.Index, s.Stamp, s.Snapshot = "a", "same", &q
		s.observeWarmup(q, now, cfg)
		e.states["a.json"] = s
	}
	w, err := openWarmupWorker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.ledger.close()
	defer w.cpa.client.CloseIdleConnections()
	w.probe.endpoint = server.URL + "/probe"
	key := warmupMemberKey("synthetic-account", "test-user")
	if ok, err := w.ledger.claim(key, now.Add(-6*time.Hour), now, false); !ok || err != nil {
		t.Fatalf("seeding prior claim: %v %v", ok, err)
	}
	newReset := boundary.Add(7 * 24 * time.Hour)
	apply(-time.Minute, 100, boundary)
	apply(time.Minute, 0, newReset)
	if len(e.warmupCandidates()) != 0 {
		t.Fatal("queued warmup on first ready read")
	}
	apply(2*time.Minute, 0, newReset)
	c := e.warmupCandidates()
	if len(c) != 1 || !c[0].recovery {
		t.Fatalf("missing confirmed recovery: %+v", c)
	}
	e.states["copy.json"] = e.states["a.json"]
	if taken, _ := w.process(context.Background(), e, c[0]); taken || sent.Load() != 0 {
		t.Fatal("sent with ambiguous credential")
	}
	delete(e.states, "copy.json")
	if taken, usable := w.process(context.Background(), e, c[0]); !taken || !usable || sent.Load() != 1 || len(w.ledger.retries) != 0 {
		t.Fatal("expected one warmup and no retry for the recovery")
	}
	apply(3*time.Minute, 0, newReset)
	if len(e.warmupCandidates()) != 0 || e.warmupStillReady(c[0]) {
		t.Fatal("queued another warmup for the same recovery")
	}
}

func TestWarmupConfirmedFromStableResetEvenWhenPercentRoundsDown(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	cfg := config{MaxAge: 5 * time.Minute, WarmupModel: "gpt-test"}
	s := accountState{WarmupSentAt: now, WarmupStatus: "sent"}
	end := now.Add(warmupWindow)
	apply := func(after time.Duration, ends time.Time) {
		at := now.Add(after)
		s.observeWarmup(warmupSnapshot(at, ends, 0), at, cfg)
	}
	apply(time.Minute, end)
	apply(time.Minute+2*time.Second, end)
	if s.WarmupStatus != "sent" {
		t.Fatal("premature confirmation")
	}
	// CPA persists verification state in the auth file, which invalidates
	// cached routing quota without discarding same-account attribution.
	var refreshed accountState
	refreshed.carryWarmupAcrossCredentialWrite(s)
	s = refreshed
	apply(2*time.Minute, end)
	if s.WarmupStatus != "confirmed" || !s.WarmupWindow.activeEnds.Equal(end) {
		t.Fatal("did not confirm stable deadline")
	}
}
