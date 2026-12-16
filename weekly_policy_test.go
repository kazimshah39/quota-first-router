package main

import (
	"testing"
	"time"
)

func TestWeeklyResetPriority(t *testing.T) {
	weeklyAt := func(s accountState, until time.Duration) {
		s.Snapshot.Weekly.ResetsAt = ptrTime(testNow.Add(until))
		s.Snapshot.weeklyPriorityWindow = &s.Snapshot.Weekly
	}
	for _, tt := range []struct {
		name   string
		off    bool
		change func(map[string]accountState)
		want   string
		reason string
	}{
		{"off by default", true, nil, "a", "earliest_five_hour_reset"},
		{"lower tier near weekly reset", false, nil, "d", "near_weekly_reset"},
		{"exactly 12 hours", false, func(s map[string]accountState) { weeklyAt(s["d"], 12*time.Hour) }, "d", "near_weekly_reset"},
		{"just outside 12 hours", false, func(s map[string]accountState) { weeklyAt(s["d"], 12*time.Hour+time.Nanosecond) }, "a", "earliest_five_hour_reset"},
		{"earliest of multiple deadlines", false, func(s map[string]accountState) { weeklyAt(s["b"], 7*time.Hour) }, "b", "near_weekly_reset"},
		{"equal deadline uses tier", false, func(s map[string]accountState) { weeklyAt(s["b"], 8*time.Hour) }, "b", "near_weekly_reset"},
		{"same tier and weekly deadline uses five-hour reset", false, func(s map[string]accountState) { weeklyAt(s["a"], 8*time.Hour); weeklyAt(s["b"], 8*time.Hour) }, "a", "near_weekly_reset"},
		{"all equal uses ID", false, func(s map[string]accountState) {
			weeklyAt(s["a"], 8*time.Hour)
			weeklyAt(s["b"], 8*time.Hour)
			s["a"].Snapshot.FiveHour.ResetsAt = s["b"].Snapshot.FiveHour.ResetsAt
		}, "a", "near_weekly_reset"},
		{"five-hour empty", false, func(s map[string]accountState) { s["d"].Snapshot.FiveHour.Utilization = ptrFloat(100) }, "a", "earliest_five_hour_reset"},
		{"weekly empty", false, func(s map[string]accountState) { s["d"].Snapshot.Weekly.Utilization = ptrFloat(100) }, "a", "earliest_five_hour_reset"},
		{"model empty", false, func(s map[string]accountState) {
			s["d"].Snapshot.Models = map[string][]quotaWindow{"gpt-test": {{Utilization: ptrFloat(100)}}}
		}, "a", "earliest_five_hour_reset"},
		{"wait for refresh at reset", false, func(s map[string]accountState) { weeklyAt(s["d"], 0) }, "a", "earliest_five_hour_reset"},
		{"stale", false, func(s map[string]accountState) { s["d"].Snapshot.ReadAt = testNow.Add(-time.Hour) }, "a", "earliest_five_hour_reset"},
		{"free", false, func(s map[string]accountState) { s["d"].Snapshot.PlanType = "free" }, "a", "earliest_five_hour_reset"},
		{"no confirmed weekly duration", false, func(s map[string]accountState) { s["d"].Snapshot.weeklyPriorityWindow = nil }, "a", "earliest_five_hour_reset"},
		{"unknown top tier with no override delegates", false, func(s map[string]accountState) { delete(s, "b"); delete(s, "d") }, "", "tier_quota_unknown_delegate"},
		{"known weekly override works with unknown top tier", false, func(s map[string]accountState) { delete(s, "b") }, "d", "near_weekly_reset"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := map[string]accountState{"a": readyState(20, 30), "b": readyState(120, 20), "d": readyState(240, 10)}
			weeklyAt(s["d"], 8*time.Hour)
			if tt.change != nil {
				tt.change(s)
			}
			var window time.Duration
			if !tt.off {
				window = defaultWeeklyPriorityHours * time.Hour
			}
			d := choose(fixtureRequest(), s, testNow, ranking{maxAge: 5 * time.Minute, weekly: window})
			if d.AuthID != tt.want || d.Reason != tt.reason || (d.WeeklyReset != nil) != (tt.reason == "near_weekly_reset") {
				t.Fatalf("got %+v; want %q (%s)", d, tt.want, tt.reason)
			}
		})
	}
}

func TestWeeklyPriorityRequiresExplicitStandardWeeklyWindow(t *testing.T) {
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
