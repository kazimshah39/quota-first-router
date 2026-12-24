package main

import (
	"fmt"
	"testing"
	"time"
)

func TestDelayedResetChecks(t *testing.T) {
	pending := func() accountState {
		s := readyState(90, 100)
		s.Snapshot.warmupAccountKey, s.Snapshot.tokenDigest = "member", "digest"
		s.Snapshot.ReadAt = testNow.Add(time.Second)
		s.resetConfirmation = &resetConfirmation{member: "member", digest: "digest", guard: "captured", redeemedAt: testNow}
		return s
	}
	s := pending()
	for _, delay := range []time.Duration{3, 7, 15, 25, 60} {
		now := s.Snapshot.ReadAt
		s.NextRefresh = now.Add(time.Minute)
		s.followReset(now, time.Minute)
		if s.NextRefresh.Sub(now) != delay*time.Second || (s.resetConfirmation != nil) != (delay != 60) {
			t.Fatalf("expected %ds, got %v (pending %v)", delay, s.NextRefresh.Sub(now), s.resetConfirmation != nil)
		}
		s.Snapshot.ReadAt = s.NextRefresh
	}
	for name, change := range map[string]func(*accountState){
		"restored":   func(s *accountState) { s.Snapshot.FiveHour.Utilization = ptrFloat(0) },
		"backoff":    func(s *accountState) { s.LastError = "quota_http_429" },
		"member":     func(s *accountState) { s.Snapshot.warmupAccountKey = "new" },
		"credential": func(s *accountState) { s.Snapshot.tokenDigest = "new" },
		"late":       func(s *accountState) { s.Snapshot.ReadAt = testNow.Add(59 * time.Second) },
		"old":        func(s *accountState) { s.Snapshot.ReadAt = testNow },
	} {
		s := pending()
		change(&s)
		next := testNow.Add(3 * time.Minute)
		s.NextRefresh = next
		s.followReset(s.Snapshot.ReadAt, time.Minute)
		if s.resetConfirmation != nil || !s.NextRefresh.Equal(next) {
			t.Errorf("%s retained a guard or changed normal refresh", name)
		}
	}
}

func TestAmbiguousWindowNeverHidesExhaustion(t *testing.T) {
	now := time.Now()
	for _, seconds := range []int{18000, 604800} {
		raw := fmt.Sprintf(`{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":100,"limit_window_seconds":%d,"reset_at":%d},"secondary_window":{"used_percent":0,"limit_window_seconds":%d,"reset_at":%d}}}`, seconds, now.Unix()+3600, seconds, now.Unix()+7200)
		s, err := parseCodexQuota([]byte(raw), now)
		if err != nil || !s.ambiguous || s.availability("", now, time.Minute) != "exhausted" || s.weeklyPriorityWindow != nil || s.warmupFiveHourReported {
			t.Fatalf("duplicate %d: %+v %v", seconds, s, err)
		}
	}
}
func TestResetCooldownNeedsFreshRoomInEveryReportedWindow(t *testing.T) {
	now := time.Now()
	ready := func(raw string) quotaSnapshot {
		s, err := parseCodexQuota([]byte(raw), now)
		if err != nil {
			t.Fatal(err)
		}
		s.warmupAccountKey = "member"
		return s
	}
	base := `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_at":%d},"secondary_window":{"used_percent":%d,"limit_window_seconds":604800,"reset_after_seconds":3600}}%s}`
	ok := ready(fmt.Sprintf(base, now.Add(time.Hour).Unix(), 0, ""))
	if !resetQuotaRestored(ok, "member", now.Add(-time.Second), now, time.Minute) || resetQuotaRestored(ok, "other", now.Add(-time.Second), now, time.Minute) || resetQuotaRestored(ok, "member", now, now, time.Minute) {
		t.Fatal("wrong account or read-time decision")
	}
	if resetQuotaRestored(ready(fmt.Sprintf(base, now.Add(time.Hour).Unix(), 100, "")), "member", now.Add(-time.Second), now, time.Minute) {
		t.Fatal("cleared with exhausted weekly quota")
	}
	model := `,"additional_rate_limits":[{"limit_name":"gpt-test","rate_limit":{"primary_window":{"used_percent":100,"limit_window_seconds":18000,"reset_after_seconds":3600}}}]`
	if resetQuotaRestored(ready(fmt.Sprintf(base, now.Add(time.Hour).Unix(), 0, model)), "member", now.Add(-time.Second), now, time.Minute) {
		t.Fatal("cleared credential-wide state while a model limit remained")
	}
}
