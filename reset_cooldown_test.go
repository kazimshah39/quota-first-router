package main

import (
	"fmt"
	"testing"
	"time"
)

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
