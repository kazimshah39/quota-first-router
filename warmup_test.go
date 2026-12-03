package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func warmupSnapshot(at, reset time.Time, used float64) quotaSnapshot {
	weeklyUsed := 10.0
	weeklyReset := at.Add(24 * time.Hour)
	return quotaSnapshot{
		Provider: "codex", ReadAt: at,
		FiveHour:               &quotaWindow{Utilization: &used, ResetsAt: &reset},
		Weekly:                 quotaWindow{Utilization: &weeklyUsed, ResetsAt: &weeklyReset},
		warmupAccountKey:       warmupMemberKey("synthetic-account", "test-user"),
		warmupFiveHourReported: true,
		warmupAbsoluteReset:    true,
		warmupProviderAllows:   true,
	}
}

func TestWarmupDefaultModel(t *testing.T) {
	const enabled = "warmup_after_reset: true\nwarmup_cpa_url: http://127.0.0.1:8317\n"
	// Use an absolute path on every supported test platform.
	base := enabled + fmt.Sprintf("warmup_state_dir: %q\n", t.TempDir())
	for _, test := range []struct{ suffix, want string }{
		{"", "gpt-6-luna"},
		{"warmup_model: \"\"\n", "gpt-6-luna"},
		{"warmup_model: null\n", "gpt-6-luna"},
		{"warmup_model: gpt-5.6-terra\n", "gpt-5.6-terra"},
	} {
		cfg, err := decodeConfig([]byte(base + test.suffix))
		if err != nil || !cfg.WarmupEnabled || cfg.WarmupModel != test.want {
			t.Fatalf("config %q selected %q, want %q (%v)", test.suffix, cfg.WarmupModel, test.want, err)
		}
	}
	if _, err := decodeConfig([]byte(base + "warmup_model: not-a-model\n")); err == nil {
		t.Fatal("accepted an invalid explicit model")
	}
}

func TestWarmupNaturalReset(t *testing.T) {
	boundary := time.Unix(2_000_000_000, 0)
	var state warmupWindowState
	first := boundary.Add(30 * time.Second)
	second := first.Add(time.Minute)
	for _, tc := range []struct {
		name    string
		sample  quotaSnapshot
		wantDue bool
	}{
		{"active", warmupSnapshot(boundary.Add(-time.Minute), boundary, 80), false},
		{"minor boundary drift", warmupSnapshot(boundary.Add(-45*time.Second), boundary.Add(2*time.Second), 80), false},
		{"one idle observation", warmupSnapshot(first, first.Add(warmupWindow), 0), false},
		{"same observation repeated", warmupSnapshot(first, first.Add(warmupWindow), 0), false},
		{"idle horizon slides", warmupSnapshot(second, second.Add(warmupWindow), 0), true},
		{"still same cycle after slide", warmupSnapshot(second.Add(time.Minute), second.Add(warmupWindow+time.Minute), 0), true},
		{"real request activated next window", warmupSnapshot(second.Add(2*time.Minute), second.Add(warmupWindow), 1), false},
	} {
		got := state.observe(tc.sample, tc.sample.ReadAt, 5*time.Minute)
		if tc.wantDue && !got.Equal(boundary) || !tc.wantDue && !got.IsZero() {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}

func TestWarmupUncertainReset(t *testing.T) {
	boundary := time.Unix(2_000_000_000, 0)
	active := warmupSnapshot(boundary.Add(-time.Minute), boundary, 80)
	one := boundary.Add(time.Minute)
	two := one.Add(time.Minute)
	idle := warmupSnapshot(one, one.Add(warmupWindow), 0)
	later := warmupSnapshot(two, two.Add(warmupWindow), 0)
	for _, c := range []struct {
		name string
		use  []quotaSnapshot
		now  time.Time
	}{
		{"stale after missed polling", []quotaSnapshot{active, idle, later}, boundary.Add(11 * time.Minute)},
		{"stale", []quotaSnapshot{active, idle, later}, two.Add(5 * time.Minute)},
		{"zero but fixed boundary", []quotaSnapshot{active, idle, warmupSnapshot(two, one.Add(warmupWindow), 0)}, two},
		{"no absolute reset", []quotaSnapshot{active, idle, func() quotaSnapshot { s := later; s.warmupAbsoluteReset = false; return s }()}, two},
		{"credential changed accounts", []quotaSnapshot{active, idle, func() quotaSnapshot {
			s := later
			s.warmupAccountKey = warmupMemberKey("different", "test-user")
			return s
		}()}, two},
		{"real traffic starts between idle readings", []quotaSnapshot{active, idle, warmupSnapshot(two, two.Add(warmupWindow-5*time.Second), 1)}, two},
	} {
		t.Run(c.name, func(t *testing.T) {
			var state warmupWindowState
			for i, s := range c.use {
				now := s.ReadAt
				if i == len(c.use)-1 {
					now = c.now
				}
				if got := state.observe(s, now, 5*time.Minute); !got.IsZero() {
					t.Fatalf("uncertain observation triggered warmup for %v", got)
				}
			}
		})
	}
}

func TestWarmupAlreadyIdleKeepsOneMarker(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	var w warmupWindowState
	for i := range 4 {
		at := now.Add(time.Duration(i) * time.Minute)
		got := w.observe(warmupSnapshot(at, at.Add(warmupWindow), 0), at, 2*time.Minute)
		if i == 0 && !got.IsZero() || i > 0 && !got.Equal(now) || !w.activeEnds.IsZero() {
			t.Fatalf("sample %d reset marker = %v, active boundary = %v", i, got, w.activeEnds)
		}
	}
	// Real work can start the clock even when its usage rounds to zero.
	at := now.Add(4 * time.Minute)
	end := at.Add(warmupWindow - time.Minute)
	if got := w.observe(warmupSnapshot(at, end, 0), at, 2*time.Minute); !got.IsZero() || !w.idleSince.IsZero() || !w.activeEnds.Equal(end) {
		t.Fatalf("stable zero-use reset not recognized: due %v, state %#v", got, w)
	}
}

func TestWarmupFailedReadBreaksIdleProof(t *testing.T) {
	boundary := time.Unix(2_000_000_000, 0)
	var state warmupWindowState
	for _, at := range []time.Time{boundary.Add(-time.Minute), boundary.Add(time.Minute)} {
		used, reset := 0.0, at.Add(warmupWindow)
		if at.Before(boundary) {
			used, reset = 20, boundary
		}
		state.observe(warmupSnapshot(at, reset, used), at, 5*time.Minute)
	}
	state.breakIdleEvidence()
	second := boundary.Add(2 * time.Minute)
	if got := state.observe(warmupSnapshot(second, second.Add(warmupWindow), 0), second, 5*time.Minute); !got.IsZero() {
		t.Fatalf("counted idle evidence across a failed read: %v", got)
	}
	third := second.Add(time.Minute)
	if got := state.observe(warmupSnapshot(third, third.Add(warmupWindow), 0), third, 5*time.Minute); !got.Equal(boundary) {
		t.Fatalf("lost active boundary across a failed read: %v", got)
	}
}

func TestWarmupQuotaEvidence(t *testing.T) {
	at := time.Unix(2_000_000_000, 0)
	windows := `"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_at":2000018000},"secondary_window":{"used_percent":10,"limit_window_seconds":604800,"reset_at":2000086400}`
	credits := `,"credits":{"has_credits":false,"unlimited":false,"balance":"0.00"}`
	for _, tc := range []struct {
		name  string
		main  string
		extra string
		ready bool
	}{
		{"explicit eligible", `"allowed":true,"limit_reached":false,` + windows, credits, true},
		{"Team with no credits field", `"allowed":true,"limit_reached":false,` + windows, `,"plan_type":"team"`, true},
		{"Team with no balance", `"allowed":true,"limit_reached":false,` + windows, `,"plan_type":"team","credits":{"has_credits":false,"unlimited":false}`, true},
		{"paid balance", `"allowed":true,"limit_reached":false,` + windows, strings.Replace(credits, `"0.00"`, `1`, 1), true},
		{"unlimited", `"allowed":true,"limit_reached":false,` + windows, strings.Replace(credits, `"unlimited":false`, `"unlimited":true`, 1), true},
		{"incomplete credits", `"allowed":true,"limit_reached":false,` + windows, `,"credits":{"balance":0}`, true},
		{"missing allowance confirmation", `"limit_reached":false,` + windows, credits, false},
		{"global block", `"allowed":false,"limit_reached":true,` + windows, credits, false},
		{"guessed duration", `"allowed":true,"limit_reached":false,` + strings.Replace(windows, `"limit_window_seconds":18000,`, ``, 1), credits, false},
		{"relative reset alone", `"allowed":true,"limit_reached":false,` + strings.Replace(windows, `"reset_at":2000018000`, `"reset_after_seconds":18000`, 1), credits, false},
		{"weekly exhausted", `"allowed":true,"limit_reached":false,` + strings.Replace(windows, `"used_percent":10`, `"used_percent":100`, 1), credits, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := parseCodexQuota([]byte(fmt.Sprintf(`{"rate_limit":{%s}%s}`, tc.main, tc.extra)), at)
			if err != nil {
				t.Fatal(err)
			}
			s.warmupAccountKey = warmupMemberKey("synthetic-account", "test-user")
			if got := warmupQuotaReady(s, "gpt-test", at, 5*time.Minute); got != tc.ready {
				t.Fatalf("warmup ready = %v, want %v", got, tc.ready)
			}
			s.PlanType = "Free"
			if warmupQuotaReady(s, "gpt-test", at, 5*time.Minute) {
				t.Fatal("confirmed Free should never warm up")
			}
			raw, err := json.Marshal(s)
			if err != nil || strings.Contains(string(raw), "warmup") || strings.Contains(string(raw), s.warmupAccountKey) {
				t.Fatalf("private warmup evidence leaked: %s (%v)", raw, err)
			}
		})
	}
}
