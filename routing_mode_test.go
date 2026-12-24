package main

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestSmartRoutingIgnoresLegacySettings(t *testing.T) {
	for _, raw := range []string{
		"",
		"routing_mode: tier_priority\nweekly_reset_priority: true\nweekly_reset_priority_hours: 48",
		"routing_mode: earliest_reset\nweekly_reset_priority: false",
	} {
		cfg, err := decodeConfig([]byte(raw))
		if err != nil {
			t.Fatal(raw, err)
		}
		e := newEngine(nil, nil, cfg)
		e.now = func() time.Time { return testNow }
		e.states = map[string]accountState{"a": readyState(20, 50), "b": readyState(20, 10), "d": readyState(15, 90)}
		q := e.states["a"].Snapshot
		q.Weekly.ResetsAt = ptrTime(testNow.Add(time.Hour))
		q.weeklyPriorityWindow = &q.Weekly
		if got := e.pick(fixtureRequest()); !got.Handled || got.AuthID != "d" || e.last.Reason != "smart_reset" {
			t.Fatalf("settings %q: %+v", raw, e.last)
		}
	}
}

func TestSmartRoutingRespectsHostPin(t *testing.T) {
	r := fixtureRequest()
	r.Options.Metadata = map[string]any{"pinned_auth_id": "d"}
	states := map[string]accountState{"a": readyState(10, 20), "b": readyState(20, 10), "d": readyState(90, 30)}
	if d := choose(r, states, testNow, ranking{maxAge: time.Minute}); d.AuthID != "d" {
		t.Fatalf("picked around an explicit pin: %+v", d)
	}
}

func TestSmartForecastRequiresCurrentEvidence(t *testing.T) {
	r := fixtureRequest()
	s := map[string]accountState{"a": readyState(10, 20), "b": readyState(20, 10), "d": readyState(90, 30)}
	d := s["d"]
	d.Index = "index-d"
	d.learning.activity.Epoch = "fixture"
	s["d"] = d
	plan := projection{snapshot: d.Snapshot, deadline: *d.Snapshot.FiveHour.ResetsAt, gain: 2, until: testNow.Add(time.Minute)}
	for _, tt := range []struct {
		name         string
		change       func(*projection)
		want, reason string
	}{
		{"current", nil, "d", "smart_forecast"},
		{"expired", func(p *projection) { p.until = testNow }, "a", "smart_reset"},
		{"superseded snapshot", func(p *projection) { p.snapshot = readyState(90, 30).Snapshot }, "a", "smart_reset"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := plan
			if tt.change != nil {
				tt.change(&p)
			}
			got := choose(r, s, testNow, ranking{maxAge: time.Minute, plans: map[string]projection{"d": p}})
			if got.AuthID != tt.want || got.Reason != tt.reason {
				t.Fatalf("got %+v; want %q (%s)", got, tt.want, tt.reason)
			}
		})
	}
}

func TestSmartReservationsRequireSelectionID(t *testing.T) {
	cfg, err := decodeConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	e := newEngine(nil, nil, cfg)
	e.now = func() time.Time { return testNow }
	e.states = map[string]accountState{"a": readyState(10, 99.99), "b": readyState(20, 10), "d": readyState(30, 100)}
	for id, state := range e.states {
		state.Index = "index-" + id
		e.states[id] = state
	}
	// A real selection ID on an unhandled pick must not reserve anything.
	unknown := fixtureRequest()
	unknown.Candidates = unknown.Candidates[:1]
	unknown.Candidates[0].ID = "unknown"
	unknown.Options.Metadata = map[string]any{pluginapi.SelectionIDMetadataKey: "123e4567-e89b-42d3-a456-123456789000"}
	if got := e.pick(unknown); got.Handled || got.AuthID != "" {
		t.Fatalf("handled unknown quota: %+v", got)
	}
	// Repeated picks without a selection ID must not consume the last headroom.
	for range 8 {
		if got := e.pick(fixtureRequest()); !got.Handled || got.AuthID != "a" {
			t.Fatalf("pick without selection ID reserved quota: %+v", got)
		}
	}
	if len(e.usage.pending) != 0 {
		t.Fatal("unhandled or unidentified picks reserved quota")
	}
	const n = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan pluginapi.SchedulerPickResponse, n)
	for i := range n {
		wg.Go(func() {
			r := fixtureRequest()
			r.Options.Metadata = map[string]any{pluginapi.SelectionIDMetadataKey: fmt.Sprintf("123e4567-e89b-42d3-a456-%012d", i)}
			<-start
			results <- e.pick(r)
		})
	}
	close(start)
	wg.Wait()
	close(results)
	counts := map[string]int{}
	for got := range results {
		if !got.Handled {
			t.Fatalf("delegated despite available quota: %+v", got)
		}
		counts[got.AuthID]++
	}
	if counts["a"] != 1 || counts["b"] != n-1 || len(e.usage.pending) != n {
		t.Fatalf("unexpected concurrent picks: %v, reservations: %d", counts, len(e.usage.pending))
	}
}
