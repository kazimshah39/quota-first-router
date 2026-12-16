package main

import (
	"testing"
	"time"
)

func TestRoutingModes(t *testing.T) {
	cfg, err := decodeConfig(nil)
	if err != nil || cfg.RoutingMode != tierPriority {
		t.Fatalf("default: %v %v", cfg.RoutingMode, err)
	}
	for _, bad := range []string{"all", "tier", "true", "''"} {
		if _, err := decodeConfig([]byte("routing_mode: " + bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	cfg, err = decodeConfig([]byte("routing_mode: earliest_reset\nweekly_reset_priority: true"))
	if err != nil || cfg.selectionPolicy() != "near_weekly_reset_then_earliest_reset" {
		t.Fatal(cfg, err)
	}
	e := newEngine(nil, nil, cfg)
	e.now = func() time.Time { return testNow }
	r := fixtureRequest()
	r.Candidates[0].Priority = -5
	s := map[string]accountState{"a": readyState(20, 99), "b": readyState(20, 1), "d": readyState(15, 99)}
	e.states = s
	want := func(id, reason string) {
		t.Helper()
		if got := e.pick(r); got.AuthID != id || e.last.Reason != reason {
			t.Fatalf("want %q %q, got %+v", id, reason, e.last)
		}
	}
	want("d", earliestReset)
	s["d"].Snapshot.FiveHour.Utilization = ptrFloat(100)
	want("a", earliestReset) // lower priority, less left, same time as B
	for _, id := range []string{"b", "a"} {
		q := s[id].Snapshot
		q.Weekly.ResetsAt = ptrTime(testNow.Add(time.Hour))
		q.weeklyPriorityWindow = &q.Weekly
	}
	want("a", "near_weekly_reset")
	s["a"].Snapshot.FiveHour.ResetsAt = ptrTime(testNow.Add(30 * time.Minute))
	want("b", "near_weekly_reset")
	e.cfg.WeeklyResetPriority = false
	b := s["b"]
	b.WarmupWindow.idleSince = testNow.Add(-time.Minute)
	b.Snapshot.FiveHour.Utilization = ptrFloat(0)
	s["b"] = b
	want("a", earliestReset)
	s["a"].Snapshot.FiveHour.ResetsAt = nil
	want("b", earliestReset)
	delete(s, "b")
	want("a", "usable_unknown_reset")
	delete(s, "a")
	want("", "quota_unknown_delegate")
}
