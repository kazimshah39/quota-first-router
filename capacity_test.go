package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestCapacityBurstRecovery(t *testing.T) {
	run := func(recovery bool) int {
		e, r := pairedRoutes()
		now := testNow
		e.now = func() time.Time { return now }
		s := e.states["a"]
		end := testNow.Add(93 * time.Minute)
		e.states["b"].Snapshot.FiveHour.ResetsAt = &end
		*s.Snapshot.FiveHour.Utilization = 98.5 // one active + next request is tight; zero is not
		e.states["a"] = s
		previous, switches := "", 0
		for i := 0; i < 20; i++ {
			s = e.states["a"]
			s.learning.activity.Active = (i + 1) % 2
			e.states["a"] = s
			if !recovery {
				e.recovery = nil
			}
			got := e.pick(r).AuthID
			if previous != "" && got != previous {
				switches++
			}
			if recovery && i == 1 && (e.last.Reason != "smart_recovery" || e.last.Comparison.Basis != "recovery") {
				t.Fatalf("recovery explanation: %+v", e.last)
			}
			previous = got
			now = now.Add(time.Second)
		}
		return switches
	}
	without, with := run(false), run(true)
	t.Logf("20 alternating capacity readings: %d reversals without recovery, %d with recovery", without, with)
	if without != 19 || with != 0 {
		t.Fatalf("unexpected reversals %d/%d", without, with)
	}
}

func TestCapacityRecoverySafeguards(t *testing.T) {
	setup := func() (*engine, pluginapi.SchedulerPickRequest, *time.Time) {
		e, r := pairedRoutes()
		now := testNow
		e.now = func() time.Time { return now }
		s := e.states["a"]
		*s.Snapshot.FiveHour.Utilization = 98.5
		s.learning.activity.Active = 1
		e.states["a"] = s
		if e.pick(r).AuthID != "b" {
			t.Fatal("capacity pass-over")
		}
		s = e.states["a"]
		s.learning.activity.Active = 0
		e.states["a"] = s
		return e, r, &now
	}
	t.Run("expiry", func(t *testing.T) {
		e, r, now := setup()
		*now = now.Add(time.Minute)
		if e.pick(r).AuthID != "a" {
			t.Fatal("expired margin")
		}
	})
	t.Run("meaningful recovery", func(t *testing.T) {
		e, r, _ := setup()
		*e.states["a"].Snapshot.FiveHour.Utilization = 97
		if e.pick(r).AuthID != "a" {
			t.Fatal("recovery not cleared")
		}
	})
	t.Run("pin and only", func(t *testing.T) {
		e, r, _ := setup()
		r.Options.Metadata = map[string]any{"pinned_auth_id": "a"}
		if e.pick(r).AuthID != "a" {
			t.Fatal("pin")
		}
		r.Options.Metadata = nil
		r.Candidates = r.Candidates[:1]
		if e.pick(r).AuthID != "a" {
			t.Fatal("only")
		}
	})
	t.Run("imminent reset", func(t *testing.T) {
		e, r, now := setup()
		end := now.Add(5 * time.Minute)
		e.states["a"].Snapshot.FiveHour.ResetsAt = &end
		if e.pick(r).AuthID != "a" {
			t.Fatal("imminent reset")
		}
	})
	t.Run("identity", func(t *testing.T) {
		e, r, _ := setup()
		s := e.states["a"]
		s.Stamp = "new"
		e.states["a"] = s
		if e.pick(r).AuthID != "a" {
			t.Fatal("identity change")
		}
	})
	t.Run("model", func(t *testing.T) {
		e, r, _ := setup()
		r.Model = "other"
		if e.pick(r).AuthID != "a" {
			t.Fatal("cross model")
		}
	})
	t.Run("overload", func(t *testing.T) {
		e, r, now := setup()
		s := e.states["b"]
		e.routes.overloads = map[routeKey]time.Time{{s.usageKey(), routeModel(r.Model)}: now.Add(time.Minute)}
		if e.pick(r).AuthID != "a" {
			t.Fatal("overload")
		}
	})
}

func TestCapacityActivityFreshness(t *testing.T) {
	e, _ := pairedRoutes()
	s := e.states["a"]
	s.learning.activity.Active = 3
	maxAge := 5 * time.Minute
	if got := capacityActive(s, testNow.Add(2*time.Minute), maxAge); got != 3 {
		t.Fatalf("eligible two-minute reading: %d", got)
	}
	if got := capacityActive(s, testNow.Add(maxAge), maxAge); got != 0 {
		t.Fatalf("stale at max age: %d", got)
	}
	s.learning.baseline = s.learning.baseline.Add(-time.Second)
	if got := capacityActive(s, testNow, maxAge); got != 0 {
		t.Fatalf("unmatched reading: %d", got)
	}
}

func TestCapacityReservationPruning(t *testing.T) {
	e, r := pairedRoutes()
	now := testNow
	e.now = func() time.Time { return now }
	r.Options.Metadata = map[string]any{pluginapi.SelectionIDMetadataKey: "selection"}
	if e.pick(r).AuthID != "a" {
		t.Fatal("first pick")
	}
	if len(e.usage.pending) != 1 {
		t.Fatal("missing reservation")
	}
	s := e.states["a"]
	s.Stamp = "replacement"
	e.states["a"] = s
	r.Options.Metadata = nil
	e.pick(r)
	if len(e.usage.pending) != 0 {
		t.Fatal(fmt.Sprintf("stale reservations: %+v", e.usage.pending))
	}
}
