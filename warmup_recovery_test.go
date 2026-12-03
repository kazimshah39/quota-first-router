package main

import (
	"testing"
	"time"
)

func TestWeeklyRecoveryRequiresRolloverAndTwoReadyIdleReads(t *testing.T) {
	boundary := time.Unix(2_000_000_000, 0)
	cfg := config{WarmupModel: "gpt-test", MaxAge: 5 * time.Minute}
	for _, tc := range []struct {
		name  string
		alter func(*quotaSnapshot, int)
		want  bool
	}{
		{"recovered", nil, true},
		{"still exhausted", func(s *quotaSnapshot, i int) {
			if i > 0 {
				*s.Weekly.Utilization = 100
			}
		}, false},
		{"deadline did not roll over", func(s *quotaSnapshot, i int) {
			if i > 0 {
				s.Weekly.ResetsAt = &boundary
			}
		}, false},
		{"no proven duration", func(s *quotaSnapshot, _ int) { s.weeklyPriorityWindow = nil }, false},
		{"not exhausted before reset", func(s *quotaSnapshot, i int) {
			if i == 0 {
				*s.Weekly.Utilization = 99
			}
		}, false},
		{"model quota initially blocked", func(s *quotaSnapshot, i int) {
			if i == 1 {
				s.Models = map[string][]quotaWindow{"gpt-test": {{Utilization: ptrFloat(100)}}}
			}
		}, false},
		{"fixed timer", func(s *quotaSnapshot, i int) {
			if i > 0 {
				s.FiveHour.ResetsAt = ptrTime(boundary.Add(warmupWindow))
			}
		}, false},
		{"active usage", func(s *quotaSnapshot, i int) {
			if i > 0 {
				*s.FiveHour.Utilization = 1
			}
		}, false},
		{"changed account", func(s *quotaSnapshot, i int) {
			if i > 0 {
				s.warmupAccountKey = warmupMemberKey("different-account", "test-user")
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s accountState
			for i, rel := range []time.Duration{-time.Minute, time.Minute, 2 * time.Minute} {
				at := boundary.Add(rel)
				q := warmupSnapshot(at, at.Add(warmupWindow), 0)
				if i == 0 {
					q.Weekly = quotaWindow{Utilization: ptrFloat(100), ResetsAt: &boundary}
				} else {
					q.Weekly = quotaWindow{Utilization: ptrFloat(0), ResetsAt: ptrTime(boundary.Add(7 * 24 * time.Hour))}
				}
				if i == 0 && tc.name != "not exhausted before reset" {
					s.WarmupStatus = "quota_blocked"
				}
				q.weeklyPriorityWindow = &q.Weekly
				if tc.alter != nil {
					tc.alter(&q, i)
				}
				s.Snapshot = &q
				s.observeWarmup(q, at, cfg)
				if i < 2 && s.WarmupCycle.Equal(boundary) {
					t.Fatal("recovery authorized without two ready observations")
				}
			}
			now := boundary.Add(2 * time.Minute)
			got := s.WarmupCycle.Equal(boundary) && s.WarmupRecovery && s.warmupCycleAnchored() && warmupAccountReady(s, now, cfg)
			if got != tc.want {
				t.Fatalf("recovery allowed = %t; want %t (status %s)", got, tc.want, s.WarmupStatus)
			}
			if tc.want && s.WarmupStatus != "pending" {
				t.Fatalf("stale blocked status: %s", s.WarmupStatus)
			}
		})
	}
}
