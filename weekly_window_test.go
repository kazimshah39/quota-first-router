package main

import (
	"testing"
	"time"
)

func TestSmartDeadlineFallback(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(map[string]accountState)
		want   string
	}{
		{"ignore sliding five-hour horizon", func(s map[string]accountState) {
			setIdle(s, "a")
		}, "b"},
		{"idle still has weekly deadline", func(s map[string]accountState) {
			setIdle(s, "a")
			weeklyAt(s["a"], 15*time.Minute)
		}, "a"},
		{"confirmed weekly without five-hour window", func(s map[string]accountState) {
			q := s["d"].Snapshot
			q.FiveHour, q.FiveHourAbsent = nil, true
			weeklyAt(s["d"], 5*time.Minute)
		}, "d"},
		{"weekly beyond old cutoff still beats missing", func(s map[string]accountState) {
			for _, state := range s {
				state.Snapshot.FiveHour.ResetsAt = nil
			}
			weeklyAt(s["d"], 72*time.Hour)
		}, "d"},
		{"idle and missing deadlines tie by ID", func(s map[string]accountState) {
			s["a"].Snapshot.FiveHour.ResetsAt = nil
			setIdle(s, "b")
			setIdle(s, "d")
		}, "a"},
		{"equal across window types breaks by ID", func(s map[string]accountState) {
			weeklyAt(s["d"], 10*time.Minute)
		}, "a"},
		{"equal weekly ignores secondary five-hour ordering", func(s map[string]accountState) {
			weeklyAt(s["a"], 5*time.Minute)
			weeklyAt(s["b"], 5*time.Minute)
			s["a"].Snapshot.FiveHour.ResetsAt = ptrTime(testNow.Add(time.Hour))
		}, "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := map[string]accountState{"a": readyState(10, 90), "b": readyState(20, 20), "d": readyState(30, 10)}
			tt.change(s)
			r := fixtureRequest()
			r.Candidates[0].Priority = -5
			r.Candidates[0], r.Candidates[2] = r.Candidates[2], r.Candidates[0]
			d := choose(r, s, testNow, ranking{maxAge: time.Minute})
			if d.AuthID != tt.want || d.Reason != "smart_reset" {
				t.Fatalf("got %+v; want %q", d, tt.want)
			}
		})
	}
}

func setIdle(states map[string]accountState, id string) {
	s := states[id]
	s.WarmupWindow.idleSince = testNow.Add(-time.Minute)
	s.Snapshot.FiveHour.Utilization = ptrFloat(0)
	states[id] = s
}
