//go:build !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func dispatchWorker(t *testing.T, e *engine, probe http.HandlerFunc, beforeCommit func()) *warmupWorker {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case warmupAuthFiles:
			io.WriteString(w, `{"files":[{"name":"a.json","auth_index":"a","provider":"codex","account_type":"oauth","disabled":false,"unavailable":false,"runtime_only":false,"status":"active","cooldowns":[]}]}`)
		case warmupAuthFiles + "/models":
			io.WriteString(w, `{"models":[{"id":"gpt-test"}]}`)
		case warmupPriorityPath:
			if beforeCommit != nil {
				raw, err := io.ReadAll(r.Body)
				var req warmupHandoffRequest
				if err != nil || json.Unmarshal(raw, &req) != nil {
					t.Error("invalid handoff request")
					w.WriteHeader(400)
					return
				}
				if req.Action == "commit" {
					beforeCommit()
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
			}
			testWarmupHandoff(t, w, r, false)
		case "/probe":
			probe(w, r)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	e.cfg.WarmupEndpoint, e.cfg.WarmupDirectory = server.URL, provisionWarmupState(t)
	w, err := openWarmupWorker(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.ledger.close(); w.cpa.client.CloseIdleConnections(); w.probe.client.CloseIdleConnections() })
	w.probe.endpoint = server.URL + "/probe"
	return w
}

func TestWarmupWorkerAmbiguousSendHappensOnce(t *testing.T) {
	e, c, _ := dispatchFixture(t)
	var during atomic.Value
	var calls atomic.Int32
	w := dispatchWorker(t, e, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		// The provider request runs without engine.mu.
		done := make(chan string, 1)
		go func() {
			done <- e.pick(pluginapi.SchedulerPickRequest{Provider: "codex", Model: e.cfg.WarmupModel,
				Candidates: []pluginapi.SchedulerAuthCandidate{{ID: c.id, Provider: "codex"}}}).AuthID
		}()
		select {
		case id := <-done:
			during.Store(id)
		case <-time.After(time.Second):
			during.Store("blocked")
		}
		w.WriteHeader(http.StatusBadGateway)
	}, nil)
	if sent, ok := w.process(context.Background(), e, w.candidates(e)[0]); !sent || !ok || calls.Load() != 1 {
		t.Fatalf("process: %v %v %d", sent, ok, calls.Load())
	}
	if got := during.Load(); got != c.id {
		t.Fatalf("pick during provider network = %q", got)
	}
	if e.warmupInFlight != "" || e.states[c.id].WarmupStatus != "checking" || !w.ledger.record(c.key).RetryPending {
		t.Fatalf("ambiguous result not recorded: %q", e.states[c.id].WarmupStatus)
	}
	if len(w.candidates(e)) != 0 || calls.Load() != 1 {
		t.Fatal("ambiguous send offered again")
	}
}

func TestWarmupWorkerUnsentProbeRestoresClaim(t *testing.T) {
	e, c, _ := dispatchFixture(t)
	var calls atomic.Int32
	// The row changes after the journal claim, while CPA commits.
	w := dispatchWorker(t, e, func(http.ResponseWriter, *http.Request) { calls.Add(1) }, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		s := e.states[c.id]
		s.Stamp = "new"
		e.states[c.id] = s
	})
	if sent, ok := w.process(context.Background(), e, w.candidates(e)[0]); sent || !ok || calls.Load() != 0 {
		t.Fatalf("dispatched against a changed row: %v %v %d", sent, ok, calls.Load())
	}
	if w.ledger.record(c.key) != (warmupRecord{}) || e.warmupInFlight != "" {
		t.Fatal("unsent probe kept its claim or slot")
	}
}

func TestWarmupWorkerLocalRefusalKeepsClaim(t *testing.T) {
	e, c, _ := dispatchFixture(t)
	e.cfg.ProxyURL = "ftp://invalid"
	var calls atomic.Int32
	w := dispatchWorker(t, e, func(http.ResponseWriter, *http.Request) { calls.Add(1) }, nil)
	if _, ok := w.process(context.Background(), e, w.candidates(e)[0]); !ok || calls.Load() != 0 {
		t.Fatalf("process: %v %d", ok, calls.Load())
	}
	if w.ledger.record(c.key).Claim == 0 || e.states[c.id].WarmupStatus != "refused" || e.warmupInFlight != "" {
		t.Fatal("local refusal changed journal semantics")
	}
}

type panicTransport struct{}

func (panicTransport) RoundTrip(*http.Request) (*http.Response, error) { panic("probe") }

func TestWarmupWorkerPanicReleasesProbeSlot(t *testing.T) {
	e, c, _ := dispatchFixture(t)
	w := dispatchWorker(t, e, func(http.ResponseWriter, *http.Request) {}, nil)
	w.probe.client = &http.Client{Transport: panicTransport{}}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("fixture did not panic")
			}
		}()
		w.process(context.Background(), e, w.candidates(e)[0])
	}()
	if e.warmupInFlight != "" {
		t.Fatal("panic kept the probe slot")
	}
	// A possible send keeps its claim.
	if w.ledger.record(c.key).Claim == 0 {
		t.Fatal("panic restored a possibly sent claim")
	}
}
