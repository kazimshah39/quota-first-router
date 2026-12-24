package main

import (
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var testNow = time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)

func ptrFloat(n float64) *float64    { return &n }
func ptrTime(t time.Time) *time.Time { return &t }
func readyState(minutes int, used float64) accountState {
	return accountState{Provider: "codex", Snapshot: &quotaSnapshot{Provider: "codex", ReadAt: testNow, Identity: "test", FiveHour: &quotaWindow{Utilization: ptrFloat(used), ResetsAt: ptrTime(testNow.Add(time.Duration(minutes) * time.Minute))}, Weekly: quotaWindow{Utilization: ptrFloat(10), ResetsAt: ptrTime(testNow.Add(24 * time.Hour))}}}
}
func fixtureRequest() pluginapi.SchedulerPickRequest {
	return pluginapi.SchedulerPickRequest{Provider: "codex", Providers: []string{"codex"}, Model: "gpt-test", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "a", Provider: "codex", Priority: 20}, {ID: "b", Provider: "codex", Priority: 20}, {ID: "d", Provider: "codex", Priority: 10}}}
}
func TestPolicy(t *testing.T) {
	tests := []struct {
		name         string
		change       func(*pluginapi.SchedulerPickRequest, map[string]accountState)
		want, reason string
		excluded     int
	}{
		{"earlier deadline across priorities", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["d"] = readyState(10, 10)
		}, "d", "smart_reset", 0},
		{"free skipped before ranking", func(r *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			r.Candidates[0].Priority = 100
			s["a"].Snapshot.PlanType = " Free "
			s["b"].Snapshot.PlanType = "plus"
		}, "b", "smart_reset", 1},
		{"last confirmed plan retained with stale quota", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.PlanType = "free"
			s["a"].Snapshot.ReadAt = testNow.Add(-time.Hour)
		}, "b", "smart_reset", 1},
		{"old Free snapshot not applied to replaced account", func(r *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.PlanType = "free"
			r.Candidates[0].Metadata = map[string]any{"account_id": "different"}
		}, "b", "smart_reset", 0},
		{"filename and candidate metadata cannot assert plan", func(r *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["codex-user-free.json"] = s["a"]
			r.Candidates[0].ID = "codex-user-free.json"
			r.Candidates[0].Metadata = map[string]any{"plan_type": "free"}
		}, "codex-user-free.json", "smart_reset", 0},
		{"delegation retains Free exclusions", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.PlanType = "free"
			delete(s, "b")
			s["d"].Snapshot.FiveHour.Utilization = ptrFloat(100)
		}, "", "quota_unknown_delegate", 2},
		{"only Free or exhausted", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["d"].Snapshot.PlanType = "free"
			s["a"].Snapshot.FiveHour.Utilization = ptrFloat(100)
			s["b"].Snapshot.FiveHour.Utilization = ptrFloat(100)
		}, "", "no_usable_quota", 3},
		{"earlier five-hour reset", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) { s["b"] = readyState(5, 10) }, "b", "smart_reset", 0},
		{"only lower priority has quota", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"] = readyState(20, 100)
			s["b"] = readyState(120, 100)
		}, "d", "smart_reset", 2},
		{"all exhausted", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			for k := range s {
				s[k] = readyState(20, 100)
			}
		}, "", "no_usable_quota", 3},
		{"weekly exhausted", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.Weekly.Utilization = ptrFloat(100)
		}, "b", "smart_reset", 1},
		{"stable tie", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) { s["b"] = readyState(20, 10) }, "a", "smart_reset", 0},
		{"known reset before unknown reset", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.FiveHour.ResetsAt = nil
		}, "b", "smart_reset", 0},
		{"all resets unknown", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.FiveHour.ResetsAt = nil
			s["b"].Snapshot.FiveHour.ResetsAt = nil
			s["d"].Snapshot.FiveHour.ResetsAt = nil
		}, "a", "smart_reset", 0},
		{"unknown quota does not block a known option", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) { delete(s, "a") }, "b", "smart_reset", 0},
		{"all unknown", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) { clear(s) }, "", "quota_unknown_delegate", 0},
		{"only stale or exhausted", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.ReadAt = testNow.Add(-time.Hour)
			s["b"].Snapshot.FiveHour.Utilization = ptrFloat(100)
			s["d"].Snapshot.Weekly.Utilization = ptrFloat(100)
		}, "", "quota_unknown_delegate", 2},
		{"stale snapshot", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.ReadAt = testNow.Add(-10 * time.Minute)
		}, "b", "smart_reset", 0},
		{"elapsed reset", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.FiveHour.ResetsAt = ptrTime(testNow)
		}, "b", "smart_reset", 0},
		{"elapsed plus other exhausted", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.FiveHour.ResetsAt = ptrTime(testNow)
			s["a"].Snapshot.Weekly.Utilization = ptrFloat(100)
		}, "b", "smart_reset", 1},
		{"identity change", func(r *pluginapi.SchedulerPickRequest, _ map[string]accountState) {
			r.Candidates[0].Metadata = map[string]any{"account_id": "different"}
		}, "b", "smart_reset", 0},
		{"mixed providers", func(r *pluginapi.SchedulerPickRequest, _ map[string]accountState) {
			r.Providers = append(r.Providers, "claude")
		}, "", "provider_not_exclusively_supported", 0},
		{"claude unhandled", func(r *pluginapi.SchedulerPickRequest, _ map[string]accountState) { r.Provider = "claude" }, "", "provider_not_exclusively_supported", 0},
		{"disabled", func(r *pluginapi.SchedulerPickRequest, _ map[string]accountState) {
			r.Candidates[0].Status = "disabled"
		}, "b", "smart_reset", 1},
		{"model quota", func(_ *pluginapi.SchedulerPickRequest, s map[string]accountState) {
			s["a"].Snapshot.Models = map[string][]quotaWindow{"gpt-test": {{Utilization: ptrFloat(100), ResetsAt: ptrTime(testNow.Add(time.Hour))}}}
		}, "b", "smart_reset", 1},
		{"no candidates", func(r *pluginapi.SchedulerPickRequest, _ map[string]accountState) { r.Candidates = nil }, "", "no_usable_quota", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := fixtureRequest()
			s := map[string]accountState{"a": readyState(20, 30), "b": readyState(120, 20), "d": readyState(180, 10)}
			if tt.change != nil {
				tt.change(&r, s)
			}
			d := choose(r, s, testNow, ranking{maxAge: 10 * time.Minute})
			if d.AuthID != tt.want || d.Reason != tt.reason || len(d.Excluded) != tt.excluded {
				t.Fatalf("%+v", d)
			}
		})
	}
}
func TestEnabledRouterSelectsAndFailedWorkerDelegates(t *testing.T) {
	cfg, _ := decodeConfig(nil)
	e := newEngine(nil, nil, cfg)
	e.now = func() time.Time { return testNow }
	e.states = map[string]accountState{"a": readyState(20, 100), "b": readyState(120, 100), "d": readyState(10, 10)}
	r := e.pick(fixtureRequest())
	if !r.Handled || r.AuthID != "d" {
		t.Fatalf("%+v", r)
	}
	e.failed.Store(true)
	// The pick is left to CPA: nothing chosen, excluded or rejected.
	if got := e.pick(fixtureRequest()); got.Handled || got.Reject || got.AuthID != "" || len(got.ExcludeCandidates) != 0 {
		t.Fatalf("failed worker still routing: %+v", got)
	}
}
