package main

import (
	"math"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Anonymized shape of the live pool: four quiet/learning candidates and
// one contested Plus account. No actual identity, request or quota calls.
func contestedPool(resetMinutes int) (*engine, pluginapi.SchedulerPickRequest) {
	e := smartEngine()
	r := fixtureRequest()
	r.Candidates = nil
	for _, x := range []struct {
		id         string
		five, week float64
		reset      int
	}{
		{"first", 93, 56, resetMinutes}, {"outside", 65, 23, 241}, {"c", 100, 55, 222}, {"h", 100, 15, 280}, {"i", 99, 33, 225},
	} {
		sample(e, x.id, 0, 100-x.five, 100-x.week, &hostActivity{Epoch: "live"})
		s := e.states[x.id]
		end := testNow.Add(time.Duration(x.reset) * time.Minute)
		s.Snapshot.FiveHour.ResetsAt = &end
		s.Snapshot.recoveryFive.End = end.Unix()
		if x.id == "outside" {
			for i := 5; i >= 0; i-- {
				s.learning.windows[0].observe(testNow.Add(-time.Duration(i)*time.Minute), time.Minute, 52.2/60, nil, 0)
			}
		}
		e.states[x.id] = s
		r.Candidates = append(r.Candidates, pluginapi.SchedulerAuthCandidate{ID: x.id, Provider: "codex", Attributes: map[string]string{"qfr_member": s.usageKey()}})
	}
	return e, r
}

func TestContestedPool(t *testing.T) {
	for _, tc := range []struct {
		minutes     int
		want, basis string
	}{
		{61, "outside", "outside"}, {5, "first", "deadline"}, {59, "first", "deadline"},
	} {
		e, r := contestedPool(tc.minutes)
		e.replan()
		pick := e.pick(r)
		c := e.last.Comparison
		if pick.AuthID != tc.want || c == nil || c.Basis != tc.basis || c.Alternative == nil || c.HorizonMinutes != 90 {
			t.Fatalf("%dm: %+v comparison=%+v", tc.minutes, e.last, c)
		}
		if tc.minutes != 61 {
			continue
		}
		if e.last.Reason != "smart_outside" || c.Selected.ID != "outside" || *c.Selected.FiveLeft != 65 || *c.Selected.WeeklyLeft != 23 || c.Selected.Window != "5h" || c.Selected.Confidence != "high" || math.Abs(c.Selected.Rate-52.2) > .01 || c.Selected.Exhaustion.Sub(testNow).Round(time.Minute) != 75*time.Minute || c.Alternative.ID != "first" || c.Alternative.Reset.Sub(testNow) != 61*time.Minute {
			t.Fatalf("wrong evidence: %+v vs %+v", c.Selected, c.Alternative)
		}
		// Neither later reads nor a consumer of one snapshot may rewrite history.
		*e.states["outside"].Snapshot.FiveHour.Utilization = 100
		m := e.monitor()
		*m.History.Decisions[0].Decision.Comparison.Selected.FiveLeft = 0
		m.History.Decisions[0].Decision.Comparison.Alternative.ID = "replaced"
		recorded := e.monitor().History.Decisions[0].Decision.Comparison
		if *recorded.Selected.FiveLeft != 65 || recorded.Alternative.ID != "first" {
			t.Fatal("history changed")
		}
	}
}

func TestContestedLimits(t *testing.T) {
	for _, tc := range []struct {
		name, want, basis string
		change            func(*engine, *pluginapi.SchedulerPickRequest)
	}{
		{"caller wins", "first", "pin", func(e *engine, r *pluginapi.SchedulerPickRequest) {
			r.Options.Metadata = map[string]any{"pinned_auth_id": "first"}
		}},
		{"reservations", "first", "capacity", func(e *engine, r *pluginapi.SchedulerPickRequest) {
			s := e.states["outside"]
			// Only these two accounts support this request, making the
			// capacity-limited member the actual runner-up.
			r.Candidates = r.Candidates[:2]
			s.learning.activity.Active = 65
			e.states["outside"] = s
		}},
		{"model exclusion", "first", "deadline", func(e *engine, r *pluginapi.SchedulerPickRequest) {
			e.states["outside"].Snapshot.Models = map[string][]quotaWindow{r.Model: {{Utilization: ptrFloat(100)}}}
		}},
		{"evidence expired", "first", "deadline", func(e *engine, r *pluginapi.SchedulerPickRequest) {
			e.now = func() time.Time { return testNow.Add(2 * time.Minute) }
		}},
		{"meaningful gain", "first", "gain", func(e *engine, r *pluginapi.SchedulerPickRequest) {
			p := e.plans["first"]
			p.gain = .5
			e.plans["first"] = p
		}},
		{"minor gain", "outside", "outside", func(e *engine, r *pluginapi.SchedulerPickRequest) {
			p := e.plans["first"]
			p.gain = .125
			e.plans["first"] = p
		}},
		{"prior choice", "outside", "outside", func(e *engine, r *pluginapi.SchedulerPickRequest) {
			e.routes.last = map[string]lastRoute{routeModel(r.Model): {key: e.states["first"].usageKey(), until: testNow.Add(time.Minute)}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, r := contestedPool(61)
			e.replan()
			tc.change(e, &r)
			d := e.pick(r)
			c := e.last.Comparison
			if d.AuthID != tc.want || c == nil || c.Basis != tc.basis {
				t.Fatalf("%s: %+v vs %+v", d.AuthID, c, tc)
			}
			if tc.basis == "pin" && c.Alternative != nil {
				t.Fatal("caller pin invented an alternative")
			}
		})
	}
}

func TestContestedDemand(t *testing.T) {
	for _, demand := range []float64{1, 10, 30, 60, 90, 120} {
		e, r := contestedPool(61)
		e.usage.minutes[testNow.Unix()/60%60] = demandBucket{minute: testNow.Unix() / 60, calls: demand * 115 / 40}
		e.replan()
		d := e.pick(r)
		t.Logf("%.0f typical requests/5 min: %s %s (reset %.3f, outside %.3f)", demand, d.AuthID, e.last.Comparison.Basis, e.plans["first"].gain, e.plans["outside"].gain)
		if d.AuthID != "outside" || e.last.Comparison.Basis != "outside" {
			t.Fatal("lost the close decision")
		}
	}
}

func TestContestedNoChaining(t *testing.T) {
	e, r := contestedPool(60)
	for id, mins := range map[string]int{"outside": 74, "c": 88} {
		s := e.states[id]
		left := 100 - *s.Snapshot.FiveHour.Utilization
		rate := 60 * left / float64(mins)
		s.learning.windows[0] = consumption{samples: 7, drops: 6, points: 10, lastDrop: testNow, fast: rate, medium: rate, slow: rate}
		e.states[id] = s
	}
	e.replan()
	if got := e.pick(r); got.AuthID != "outside" {
		t.Fatalf("faster but distant account jumped the queue: %+v", e.last)
	}
	if got := e.last.Comparison.Alternative.ID; got != "first" {
		t.Fatalf("runner up %s", got)
	}
}

func TestHorizonAndCompetingWindows(t *testing.T) {
	for _, tt := range []struct{ reset, want int }{{5, 12}, {13, 16}, {23, 24}, {25, 12}, {0, 12}} {
		pool := []option{{windows: [2]scenarioWindow{{reset: tt.reset}}}}
		if n := planningSlots(pool, testNow); n != tt.want {
			t.Errorf("slot %d got %d", tt.reset, n)
		}
	}
	// An apparent five-hour drain would empty after that allowance has
	// reset; it must not mask a real weekly exhaustion later in the horizon.
	e, _ := contestedPool(5)
	s := e.states["first"]
	for i, rate := range []float64{186, 32} {
		s.learning.windows[i] = consumption{samples: 6, drops: 6, points: 10, lastDrop: testNow, fast: rate, medium: rate, slow: rate}
	}
	o := project("first", s, testNow, 0, 0)
	if o.estimate.Window != "weekly" || o.estimate.Exhaustion.Sub(testNow) != 105*time.Minute || o.deadline.Sub(testNow) != 5*time.Minute || planningSlots([]option{o}, testNow) != 24 {
		t.Fatalf("lost weekly signal: %+v", o)
	}
	// Beyond the old 60-minute cutoff a real reset can supply the next burst.
	var future scenario
	future.load[13] = 3
	pool := []option{{windows: [2]scenarioWindow{{room: 1, cost: 1, reset: 13}}}}
	if rollout(pool, 0, &future, 12) != 1 || rollout(pool, 0, &future, planningSlots(pool, testNow)) != 4 {
		t.Fatal("lookahead did not simulate across reset")
	}
}
