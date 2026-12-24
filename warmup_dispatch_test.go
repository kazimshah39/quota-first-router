package main

import (
	"encoding/json"
	"testing"
	"time"
)

func dispatchFixture(t *testing.T) (*engine, warmupCandidate, credential) {
	t.Helper()
	cfg := config{WarmupEnabled: true, WarmupModel: "gpt-test", MaxAge: 5 * time.Minute, RequestTimeout: time.Second}
	const account = "synthetic-account"
	raw, err := json.Marshal(credential{Type: "codex", AccountID: account, AccessToken: testMemberToken(account, "test-user", "fixture-token")})
	if err != nil {
		t.Fatal(err)
	}
	e := newEngine(&fakeHost{raw: raw}, nil, cfg)
	e.now = func() time.Time { return testNow }
	q := warmupSnapshot(testNow, testNow.Add(warmupWindow), 0)
	q.recoveryFive = &quotaReading{0, q.FiveHour.ResetsAt.Unix()}
	q.recoveryWeek = &quotaReading{*q.Weekly.Utilization, q.Weekly.ResetsAt.Unix()}
	key := q.warmupAccountKey
	c := warmupCandidate{id: "a.json", index: "a", stamp: "old", key: key, cycle: testNow.Add(-time.Minute), first: testNow.Add(-time.Minute)}
	cred, reason := e.warmupCredential(c)
	if reason != "" {
		t.Fatal(reason)
	}
	q.tokenDigest = tokenDigest(cred)
	e.states[c.id] = accountState{Index: c.index, Stamp: c.stamp, Provider: "codex", Snapshot: &q,
		WarmupCycle: c.cycle, WarmupFirstReady: c.first,
		WarmupWindow:     warmupWindowState{key: key, idleSince: c.first, idlePairStart: c.first},
		routingConfirmed: true, learning: memberLearning{baseline: testNow, activity: hostActivity{Epoch: "test"}}}
	return e, c, cred
}

func TestWarmupDispatchExcludesResetAndSecondProbe(t *testing.T) {
	e, c, cred := dispatchFixture(t)
	if !e.prepareWarmupDispatch(t.Context(), c, cred) {
		t.Fatal("warmup not admitted")
	}
	e.resetTickets["ticket"] = resetTicket{index: c.index, id: c.id, member: c.key, expires: testNow.Add(time.Minute)}
	if code, _ := e.useReset(t.Context(), "ticket"); code != 409 {
		t.Fatalf("manual reset raced a probe: %d", code)
	}
	if e.prepareWarmupDispatch(t.Context(), c, cred) {
		t.Fatal("second probe admitted")
	}
	if _, ok := e.beginWarmupDispatch(t.Context(), c, cred); !ok || !e.states[c.id].learning.local.Equal(testNow) {
		t.Fatal("probe not recorded as local work")
	}
	e.finishWarmupDispatch(c)
	if e.warmupInFlight != "" {
		t.Fatal("probe slot not released")
	}
}

func TestWarmupDispatchRechecksIdentity(t *testing.T) {
	for name, change := range map[string]func(*engine, warmupCandidate, *credential){
		"stamp": func(e *engine, c warmupCandidate, _ *credential) {
			s := e.states[c.id]
			s.Stamp = "new"
			e.states[c.id] = s
		},
		"token":       func(_ *engine, _ warmupCandidate, cred *credential) { cred.AccessToken += "-rotated" },
		"duplicate":   func(e *engine, c warmupCandidate, _ *credential) { e.states["copy"] = e.states[c.id] },
		"list failed": func(e *engine, _ warmupCandidate, _ *credential) { e.listErr = "credential_list_failed" },
		"disabled":    func(e *engine, _ warmupCandidate, _ *credential) { e.cfg.WarmupEnabled = false },
		"in flight":   func(e *engine, _ warmupCandidate, _ *credential) { e.warmupInFlight = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			e, c, cred := dispatchFixture(t)
			if name != "in flight" && !e.prepareWarmupDispatch(t.Context(), c, cred) {
				t.Fatal("prepare failed")
			}
			change(e, c, &cred)
			if e.warmupDispatchStillReady(t.Context(), c, cred) {
				t.Fatal("stale dispatch ready for CPA commit")
			}
			if _, ok := e.beginWarmupDispatch(t.Context(), c, cred); ok {
				t.Fatal("stale dispatch admitted")
			}
		})
	}
}
