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

func testWarmupHandoff(t *testing.T, w http.ResponseWriter, r *http.Request, busy bool) {
	t.Helper()
	var req warmupHandoffRequest
	if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil {
		t.Error("invalid warmup handoff request")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	switch req.Action {
	case "acquire":
		if req.ID == "" || req.Index == "" || len(req.Member) != 64 || len(req.TokenDigest) != 64 || req.Model == "" {
			t.Error("missing exact target")
		}
		if busy {
			io.WriteString(w, `{"code":"busy"}`)
		} else {
			io.WriteString(w, `{"code":"granted","grant":"test-grant"}`)
		}
	case "commit", "release":
		if req.Grant != "test-grant" {
			t.Error("mismatched grant")
		}
		code := "ready"
		if req.Action == "release" {
			code = "released"
		}
		json.NewEncoder(w).Encode(map[string]string{"code": code})
	default:
		t.Error("unknown warmup action")
		w.WriteHeader(http.StatusBadRequest)
	}
}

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
		case warmupPriorityPath:
			testWarmupHandoff(t, w, r, false)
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
	candidates := w.candidates(e)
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
	if taken, usable := w.process(context.Background(), e, candidates[1]); taken || !usable || sent.Load() != 1 || len(w.candidates(e)) != 0 {
		t.Fatal("replayed account after reload")
	}
	e.listErr = "credential_list_failed"
	if len(w.candidates(e)) != 0 || e.warmupStillReady(candidates[0]) {
		t.Fatal("used cached candidate after roster failure")
	}
}

func TestWarmupRefusalClosesIdleEpisode(t *testing.T) {
	dir := provisionWarmupState(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case warmupAuthFiles:
			io.WriteString(w, `{"files":[{"name":"a.json","auth_index":"a","provider":"codex","account_type":"oauth","disabled":false,"unavailable":false,"runtime_only":false,"status":"active","cooldowns":[]}]}`)
		case warmupAuthFiles + "/models":
			io.WriteString(w, `{"models":[{"id":"gpt-test"}]}`)
		case warmupPriorityPath:
			testWarmupHandoff(t, w, r, false)
		case "/probe":
			calls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			t.Error("unexpected request", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := config{WarmupEnabled: true, WarmupEndpoint: server.URL, WarmupDirectory: dir, WarmupModel: "gpt-test", RequestTimeout: time.Second, MaxAge: 5 * time.Minute}
	w, err := openWarmupWorker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.ledger.close()
	defer w.cpa.client.CloseIdleConnections()
	defer w.probe.client.CloseIdleConnections()
	w.probe.endpoint = server.URL + "/probe"
	e := newEngine(testWarmupHost("synthetic-account"), nil, cfg)
	start := time.Unix(2_000_000_000, 0)
	now := start
	e.now = func() time.Time { return now }
	for _, minutes := range []int{0, 1, 11, 12, 360, 361} {
		now = start.Add(time.Duration(minutes) * time.Minute)
		q := warmupSnapshot(now, now.Add(warmupWindow), 0)
		s := e.states["a.json"]
		s.Index, s.Snapshot = "a", &q
		s.observeWarmupWithLedger(q, now, cfg, w.ledger)
		e.states["a.json"] = s
		for _, c := range w.candidates(e) {
			w.process(context.Background(), e, c)
		}
		if w.ledger.record(q.warmupAccountKey).RetryPending {
			t.Fatal("refusal opened retry")
		}
	}
	if calls.Load() != 1 || e.states["a.json"].WarmupStatus != "refused" {
		t.Fatal("refusal was not terminal")
	}
}

func TestWarmupRefillRequiresTwoUsableReadings(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	cfg := config{MaxAge: 5 * time.Minute, WarmupModel: "gpt-test"}
	var s accountState
	for i, used := range []float64{100, 100, 0, 0} {
		at := now.Add(time.Duration(i) * time.Minute)
		q := warmupSnapshot(at, at.Add(warmupWindow), 0)
		*q.Weekly.Utilization = used
		s.Snapshot = &q
		s.observeWarmup(q, at, cfg)
		if warmupAccountReady(s, at, cfg) != (i == 3) {
			t.Fatalf("wrong eligibility on read %d", i)
		}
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
