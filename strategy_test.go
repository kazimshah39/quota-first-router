package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRoutingStrategyConfigAndDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
		invalid   bool
	}{
		{"", smartMode, false}, {"routing_strategy: smart", smartMode, false},
		{"routing_strategy: earliest_reset", earliestResetMode, false},
		{"routing_strategy: other", "", true}, {"routing_strategy: ''", "", true},
	} {
		cfg, err := decodeConfig([]byte(tc.raw))
		if (err != nil) != tc.invalid {
			t.Fatalf("%q: %v", tc.raw, err)
		}
		if err != nil {
			continue
		}
		e := newEngine(nil, nil, cfg)
		e.now = func() time.Time { return testNow }
		e.states = map[string]accountState{"a": readyState(10, 20)}
		for _, value := range []any{e.status(), e.monitor()} {
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["routing_mode"] != tc.want || fields["selection_policy"] != tc.want {
				t.Fatalf("diagnostics: %s", raw)
			}
			if tc.want == earliestResetMode && strings.Contains(string(raw), `"smart":`) {
				t.Fatalf("forecast exposed: %s", raw)
			}
		}
	}
}

func TestEarliestResetIgnoresForecastAndUsesWeekly(t *testing.T) {
	s := map[string]accountState{"a": readyState(30, 20), "b": readyState(20, 10), "d": readyState(90, 30)}
	q := s["a"].Snapshot
	q.Weekly.ResetsAt = ptrTime(testNow.Add(5 * time.Minute))
	q.weeklyPriorityWindow = &q.Weekly
	d := s["d"]
	d.learning.activity.Epoch = "fixture"
	s["d"] = d
	plans := map[string]projection{"d": {snapshot: d.Snapshot, deadline: testNow.Add(time.Minute), gain: 10, until: testNow.Add(time.Minute), estimate: smartView{Exhaustion: ptrTime(testNow.Add(time.Minute)), Rate: 99, Confidence: "high"}}}
	r := ranking{maxAge: time.Minute, plans: plans, strategy: earliestResetMode}
	got := choose(fixtureRequest(), s, testNow, r)
	if got.AuthID != "a" || got.Reason != "smart_reset" || got.Comparison.HorizonMinutes != 0 || got.Comparison.Selected.Exhaustion != nil {
		t.Fatalf("earliest: %+v", got)
	}
	r.strategy = smartMode
	if got := choose(fixtureRequest(), s, testNow, r); got.AuthID != "d" || got.Reason != "smart_forecast" {
		t.Fatalf("smart: %+v", got)
	}
	request := fixtureRequest()
	request.Options.Metadata = map[string]any{"pinned_auth_id": "b"}
	r.strategy = earliestResetMode
	if got := choose(request, s, testNow, r); got.AuthID != "b" {
		t.Fatalf("pin: %+v", got)
	}
}

func TestEarliestResetAffinityAndUrgency(t *testing.T) {
	e, r := contestedPool(60)
	e.cfg.RoutingStrategy = earliestResetMode
	r.Candidates = r.Candidates[:2]
	s := e.states["outside"]
	s.Snapshot.FiveHour.ResetsAt = ptrTime(testNow.Add(70 * time.Minute))
	e.states["outside"] = s
	r.Options.Metadata = map[string]any{"caller_scope": "a", "canonical_session_id": "one"}
	digest, _ := affinityDigest(routeModel(r.Model), r)
	e.affinity.put(digest, s.usageKey(), testNow)
	if got := e.pick(r); got.AuthID != "outside" {
		t.Fatalf("affinity: %+v", got)
	}
	first := e.states["first"]
	first.Snapshot.FiveHour.ResetsAt = ptrTime(testNow.Add(3 * time.Minute))
	e.states["first"] = first
	if got := e.pick(r); got.AuthID != "first" {
		t.Fatalf("urgent reset: %+v", got)
	}
}

func TestEarliestResetDoesNotPlan(t *testing.T) {
	cfg, err := decodeConfig([]byte("routing_strategy: earliest_reset"))
	if err != nil {
		t.Fatal(err)
	}
	e := newEngine(nil, nil, cfg)
	e.now = func() time.Time { return testNow }
	e.plans = map[string]projection{"a": {gain: 1}}
	e.replan()
	if len(e.plans) != 0 {
		t.Fatal("forecast retained")
	}
}
