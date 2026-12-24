package main

import (
	"testing"
	"time"
)

func weeklyAt(s accountState, until time.Duration) {
	s.Snapshot.Weekly.ResetsAt = ptrTime(testNow.Add(until))
	s.Snapshot.weeklyPriorityWindow = &s.Snapshot.Weekly
}

func TestSmartWeeklyDeadline(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(map[string]accountState)
		want   string
	}{
		{"earliest weekly across priorities", nil, "d"},
		{"earlier five-hour beats weekly", func(s map[string]accountState) { weeklyAt(s["d"], 30*time.Minute) }, "a"},
		{"earliest of multiple weekly deadlines", func(s map[string]accountState) { weeklyAt(s["b"], time.Minute) }, "b"},
		{"five-hour empty", func(s map[string]accountState) { s["d"].Snapshot.FiveHour.Utilization = ptrFloat(100) }, "a"},
		{"weekly empty", func(s map[string]accountState) { s["d"].Snapshot.Weekly.Utilization = ptrFloat(100) }, "a"},
		{"model empty", func(s map[string]accountState) {
			s["d"].Snapshot.Models = map[string][]quotaWindow{"gpt-test": {{Utilization: ptrFloat(100)}}}
		}, "a"},
		{"wait for refresh at reset", func(s map[string]accountState) { weeklyAt(s["d"], 0) }, "a"},
		{"stale", func(s map[string]accountState) { s["d"].Snapshot.ReadAt = testNow.Add(-time.Hour) }, "a"},
		{"free", func(s map[string]accountState) { s["d"].Snapshot.PlanType = "free" }, "a"},
		{"unconfirmed weekly duration", func(s map[string]accountState) { s["d"].Snapshot.weeklyPriorityWindow = nil }, "a"},
		{"unknown alternative", func(s map[string]accountState) { delete(s, "b") }, "d"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := map[string]accountState{"a": readyState(20, 30), "b": readyState(120, 20), "d": readyState(240, 10)}
			weeklyAt(s["d"], 10*time.Minute)
			if tt.change != nil {
				tt.change(s)
			}
			d := choose(fixtureRequest(), s, testNow, ranking{maxAge: 5 * time.Minute})
			if d.AuthID != tt.want || d.Reason != "smart_reset" {
				t.Fatalf("got %+v; want %q", d, tt.want)
			}
		})
	}
}

func TestSmartDeadlineRequiresExplicitStandardWeeklyWindow(t *testing.T) {
	const five = `"primary_window":{"used_percent":10,"limit_window_seconds":18000,"reset_after_seconds":60}`
	const weekly = `"secondary_window":{"used_percent":10,"limit_window_seconds":604800,"reset_after_seconds":28800}`
	for _, tt := range []struct {
		name, raw string
		want      bool
	}{
		{"standard weekly", `{"rate_limit":{` + five + `,` + weekly + `}}`, true},
		{"unconfirmed duration", `{"rate_limit":{` + five + `,"secondary_window":{"used_percent":10,"reset_after_seconds":28800}}}`, false},
		{"monthly", `{"rate_limit":{"allowed":true,"primary_window":{"used_percent":10,"limit_window_seconds":2592000,"reset_after_seconds":28800}}}`, false},
		{"model weekly only", `{"rate_limit":{` + five + `},"additional_rate_limits":[{"limit_name":"gpt-test","rate_limit":{` + weekly + `}}]}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, err := parseCodexQuota([]byte(tt.raw), testNow)
			if err != nil || (s.weeklyPriorityWindow != nil) != tt.want {
				t.Fatalf("weekly evidence: %v; error: %v", s.weeklyPriorityWindow, err)
			}
		})
	}
}
