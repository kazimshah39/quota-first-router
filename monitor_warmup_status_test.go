package main

import (
	"testing"
	"time"
)

func TestMonitorWarmupKeepsWorkerEvidence(t *testing.T) {
	e, _ := pairedRoutes()
	e.cfg.WarmupEnabled = true
	now := e.now()
	s := e.states["a"]
	q := warmupSnapshot(now, now.Add(warmupWindow), 0)
	q.warmupAccountKey = s.Snapshot.warmupAccountKey
	s.Snapshot = &q
	s.WarmupWindow = warmupWindowState{idleSince: now.Add(-time.Minute)}
	get := func() monitorAccount {
		for _, a := range e.monitor().Accounts {
			if a.ID == "a" {
				return a
			}
		}
		t.Fatal("missing account")
		return monitorAccount{}
	}
	for _, status := range []string{"pending", "sent", "checking", "refused", "traffic_in_flight", "quota_blocked"} {
		s.WarmupStatus = status
		e.states["a"] = s
		if got := get().WarmupStatus; got != status {
			t.Errorf("status %q replaced by %q", status, got)
		}
	}
	// An expired CPA cooldown on an idle account is due again.
	s.WarmupStatus, s.WarmupCooldown = "account_cooldown", now.Add(time.Minute)
	e.states["a"] = s
	if got := get(); got.WarmupStatus != "account_cooldown" || got.WarmupCooldownUntil == nil {
		t.Errorf("active cooldown hidden: %q", got.WarmupStatus)
	}
	s.WarmupCooldown = now.Add(-time.Second)
	e.states["a"] = s
	if got := get(); got.WarmupStatus != "pending" || got.WarmupCooldownUntil != nil {
		t.Errorf("expired cooldown shown as %q", got.WarmupStatus)
	}
	// Stale and failed quota reads must not claim a current idle proof.
	s.LastError = "quota_http_503"
	e.states["a"] = s
	if got := get(); got.FiveHourIdle {
		t.Fatal("failed read retained idle confirmation")
	}
	s.LastError = ""
	old := q
	old.ReadAt = now.Add(-3 * time.Minute)
	s.Snapshot = &old
	e.states["a"] = s
	if got := get(); got.FiveHourIdle {
		t.Fatal("stale read retained idle confirmation")
	}
}

func TestMonitorHidesQuotaOutcomesWithoutFreshQuota(t *testing.T) {
	quotaOutcomes := []string{"confirmed", "sent", "checking", "window_active", "refused", "not_confirmed"}
	// CPA, account-check and wait evidence is not an attempt or timer result.
	cpaEvidence := []string{"traffic_in_flight", "credential_unavailable", "model_unavailable", "warmup_skipped", "quota_blocked"}
	for _, tc := range []struct {
		name  string
		setup func(*accountState, quotaSnapshot, time.Time)
	}{
		{"unauthorized read", func(s *accountState, _ quotaSnapshot, _ time.Time) { s.LastError = "quota_http_401" }},
		{"failed read", func(s *accountState, _ quotaSnapshot, _ time.Time) { s.LastError = "quota_http_503" }},
		{"old read", func(s *accountState, q quotaSnapshot, now time.Time) {
			q.ReadAt = now.Add(-10 * time.Minute)
			s.Snapshot = &q
		}},
		{"no snapshot", func(s *accountState, _ quotaSnapshot, _ time.Time) { s.Snapshot = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := pairedRoutes()
			e.cfg.WarmupEnabled = true
			now := e.now()
			base := e.states["a"]
			q := warmupSnapshot(now, now.Add(warmupWindow), 0)
			q.warmupAccountKey = base.Snapshot.warmupAccountKey
			get := func(status string) monitorAccount {
				s := base
				s.Snapshot = &q
				s.WarmupWindow = warmupWindowState{idleSince: now.Add(-time.Minute)}
				s.WarmupStatus = status
				tc.setup(&s, q, now)
				e.states["a"] = s
				for _, a := range e.monitor().Accounts {
					if a.ID == "a" {
						return a
					}
				}
				t.Fatal("missing account")
				return monitorAccount{}
			}
			for _, status := range quotaOutcomes {
				got := get(status)
				if got.WarmupStatus != "" || got.FiveHourIdle {
					t.Errorf("%s published as %q, idle %v", status, got.WarmupStatus, got.FiveHourIdle)
				}
				if e.states["a"].WarmupStatus != status {
					t.Errorf("%s evidence was not preserved in worker state", status)
				}
			}
			for _, status := range cpaEvidence {
				if got := get(status).WarmupStatus; got != status {
					t.Errorf("CPA evidence %q replaced by %q", status, got)
				}
			}
		})
	}

	t.Run("fresh read keeps outcomes", func(t *testing.T) {
		e, _ := pairedRoutes()
		e.cfg.WarmupEnabled = true
		s := e.states["a"]
		s.WarmupStatus = "confirmed"
		e.states["a"] = s
		for _, a := range e.monitor().Accounts {
			if a.ID == "a" && a.WarmupStatus != "confirmed" {
				t.Fatalf("fresh confirmation hidden: %q", a.WarmupStatus)
			}
		}
	})
}
