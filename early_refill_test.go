package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const refillTestWeek = 7 * 24 * time.Hour

func TestEarlyRefillEvidence(t *testing.T) {
	at := time.Unix(1800000000, 0)
	duration := 5 * time.Hour
	fullEnd := at.Add(duration).Unix()
	for _, tc := range []struct {
		name                 string
		before, first, next  float64
		gap, firstSkew, move time.Duration
		anchor, reported     time.Duration
		lastUse              time.Duration
		want                 bool
	}{
		{name: "fixed", before: 45, first: 1, next: 5, gap: time.Minute, move: -3 * time.Second, want: true},
		{name: "idle sliding with clock jitter", before: 22, gap: time.Minute, move: 63 * time.Second, want: true},
		{name: "minimum drop and spacing", before: 25, first: 5, next: 5, gap: 45 * time.Second, want: true},
		{name: "maximum spacing for fixed", before: 22, gap: 3 * time.Minute, want: true},
		{name: "maximum spacing for sliding", before: 22, gap: 3 * time.Minute, move: 3 * time.Minute, want: true},
		{name: "insufficient drop", before: 19.9, gap: time.Minute},
		{name: "second drop too small", before: 22, next: 3, gap: time.Minute},
		{name: "not near empty", before: 50, first: 5.1, next: 5.1, gap: time.Minute},
		{name: "repeat", before: 50},
		{name: "too quick", before: 50, gap: 45*time.Second - time.Nanosecond},
		{name: "too late", before: 50, gap: 3*time.Minute + time.Nanosecond},
		{name: "transient dip", before: 50, next: 50, gap: time.Minute},
		{name: "second dip", before: 50, first: 4, next: 0, gap: time.Minute},
		{name: "arbitrary movement", before: 50, gap: time.Minute, move: 30 * time.Second},
		{name: "sliding with positive usage", before: 50, first: 2, next: 2, gap: time.Minute, move: time.Minute},
		{name: "short reset", before: 50, gap: time.Minute, firstSkew: -2 * time.Hour},
		{name: "deadline too long", before: 50, gap: time.Minute, firstSkew: 30 * time.Minute},
		{name: "cycle implies start before trusted use", before: 50, gap: time.Minute, firstSkew: -20 * time.Second, lastUse: -time.Second},
		{name: "expired raw deadline", before: 50, gap: time.Minute, reported: -time.Second},
		{name: "anchor elapses between samples", before: 50, gap: time.Minute, anchor: 30 * time.Second},
		{name: "nearly the same deadline", before: 50, gap: time.Minute, anchor: duration - time.Minute},
		{name: "deadline change alone", before: 50, first: 50, next: 50, gap: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			anchor, reported, lastUse := tc.anchor, tc.reported, tc.lastUse
			if anchor == 0 {
				anchor = time.Hour
			}
			if reported == 0 {
				reported = anchor
			}
			if lastUse == 0 {
				lastUse = -time.Minute
			}
			before := quotaBaseline{end: at.Add(anchor).Unix(), read: at.Add(lastUse).Unix(), used: tc.before, reportedEnd: at.Add(reported).Unix()}
			firstEnd := fullEnd + int64(tc.firstSkew/time.Second)
			var w earlyRefillWindow
			w.bind(before)
			if w.sample(before, &quotaReading{Used: tc.first, End: firstEnd}, at, duration) {
				t.Fatal("single observation confirmed a refill")
			}
			// A healthy first reading can advance the reported end/read,
			// but it cannot replace the original anchor/high-water.
			if !w.first.read.IsZero() {
				before.reportedEnd, before.read = firstEnd, at.Unix()
			}
			if got := w.sample(before, &quotaReading{Used: tc.next, End: firstEnd + int64(tc.move/time.Second)}, at.Add(tc.gap), duration); got != tc.want {
				t.Fatalf("refill = %v, want %v", got, tc.want)
			}
		})
	}
}

type earlyRefillFetcher func(context.Context, credential) (quotaSnapshot, error)

func (f earlyRefillFetcher) Fetch(ctx context.Context, c credential) (quotaSnapshot, error) {
	return f(ctx, c)
}

func refillSnapshot(at time.Time, five, week float64, fiveEnd, weekEnd time.Time) quotaSnapshot {
	q := quotaSnapshot{Provider: "codex", ReadAt: at, warmupProviderAllows: true,
		recoveryFive: &quotaReading{five, fiveEnd.Unix()}, recoveryWeek: &quotaReading{week, weekEnd.Unix()}}
	q.FiveHour = &quotaWindow{Utilization: &five, ResetsAt: &fiveEnd}
	q.Weekly = quotaWindow{Utilization: &week, ResetsAt: &weekEnd}
	return q
}

func TestEarlyRefillAcrossPolls(t *testing.T) {
	at := time.Date(2026, time.December, 20, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		used   float64
		anchor time.Time
	}{
		{"low use", 22, time.Date(2026, time.December, 26, 4, 57, 0, 0, time.UTC)},
		{"high use", 94, time.Date(2026, time.December, 24, 19, 22, 0, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := at
			cred := credential{Type: "codex", AccountID: "acct", AccessToken: testMemberToken("acct", "member", "token")}
			h := &fakeHost{entries: []pluginapi.HostAuthFileEntry{{ID: "a", AuthIndex: "a", Provider: "codex", Status: "active"}}}
			h.raw, _ = json.Marshal(cred)
			cfg, _ := decodeConfig(nil)
			used, weekEnd := tc.used, tc.anchor
			sliding := false
			calls := 0
			newEngineAt := func() *engine {
				e := newEngine(h, earlyRefillFetcher(func(_ context.Context, c credential) (quotaSnapshot, error) {
					calls++
					if sliding {
						weekEnd = now.Add(refillTestWeek)
					}
					q := refillSnapshot(now, 0, used, now.Add(5*time.Hour), weekEnd)
					q.warmupAccountKey, q.PlanType = c.warmupMemberKey(), "plus"
					return q, nil
				}), cfg)
				e.now = func() time.Time { return now }
				return e
			}
			poll := func(e *engine, at time.Time) {
				now = at
				e.refreshQuota(t.Context())
			}
			e := newEngineAt()
			poll(e, at)
			poll(e, at) // reconciling the roster is not another quota fetch
			if calls != 1 {
				t.Fatalf("calls = %d", calls)
			}
			used, sliding = 0, true
			poll(e, at.Add(time.Minute))
			assertEarlyRefillCount(t, e, now, 0, 0)
			poll(e, at.Add(2*time.Minute))
			assertEarlyRefillCount(t, e, now, 1, 0)
			end := weekEnd.Unix()
			poll(e, at.Add(3*time.Minute))
			poll(e, tc.anchor.Add(time.Minute)) // former anchor falling due is not another reset
			assertEarlyRefillCount(t, e, now, 1, 0)
			// Even the replacement anchor falling due is not a reset if
			// the provider has only ever shown a sliding zero counter.
			poll(e, time.Unix(end, 0).Add(time.Minute))
			if got := e.states["a"].earlyRefill.windows[1].baseline; got.end != end || got.used != 0 {
				t.Fatalf("idle sliding moved the new anchor: %+v", got)
			}

			// A reload cannot carry the first confirming poll.
			used, weekEnd, sliding = tc.used, tc.anchor, false
			e = newEngineAt()
			poll(e, at)
			used, sliding = 0, true
			poll(e, at.Add(time.Minute))
			e = newEngineAt()
			poll(e, at.Add(2*time.Minute))
			poll(e, at.Add(3*time.Minute))
			assertEarlyRefillCount(t, e, now, 0, 0)
		})
	}
}

func assertEarlyRefillCount(t *testing.T, e *engine, now time.Time, wantWeekly, wantFive int) {
	t.Helper()
	var weekly, five int
	for _, ev := range e.archive.page(now, 0).Events {
		if ev.Kind != "early_refill" {
			continue
		}
		switch ev.Window {
		case "weekly":
			weekly++
		case "five_hour":
			five++
		default:
			t.Fatalf("unexpected window: %+v", ev)
		}
	}
	if weekly != wantWeekly || five != wantFive {
		t.Fatalf("early refill events = weekly:%d five_hour:%d, want weekly:%d five_hour:%d", weekly, five, wantWeekly, wantFive)
	}
}

func TestEarlyRefillPollContinuity(t *testing.T) {
	for _, tc := range []string{"standard", "expired follows natural", "error", "stale replay", "replacement", "plan change", "stamp change", "known redemption", "credit count fell", "unhealthy poll", "ambiguous window", "sign-in", "transient dip"} {
		t.Run(tc, func(t *testing.T) {
			now := testNow
			cred := credential{Type: "codex", AccountID: "acct", AccessToken: testMemberToken("acct", "member", "token")}
			h := &fakeHost{entries: []pluginapi.HostAuthFileEntry{{ID: "a", AuthIndex: "a", Provider: "codex", Status: "active"}}}
			h.raw, _ = json.Marshal(cred)
			cfg, _ := decodeConfig(nil)
			used, credits := 40.0, 3
			fiveEnd, weekEnd := now.Add(2*time.Hour), now.Add(3*24*time.Hour)
			if tc == "expired follows natural" {
				fiveEnd = now.Add(2 * time.Minute)
			}
			plan := "plus"
			var fail, replay, denied, ambiguous bool
			var last time.Time
			e := newEngine(h, earlyRefillFetcher(func(_ context.Context, c credential) (quotaSnapshot, error) {
				if fail {
					return quotaSnapshot{}, errors.New("test failure")
				}
				if !replay {
					last = now
				}
				q := refillSnapshot(last, used, 40, fiveEnd, weekEnd)
				q.warmupAccountKey, q.PlanType = c.warmupMemberKey(), plan
				q.warmupProviderAllows, q.ambiguous = !denied, ambiguous
				count := credits
				q.ResetCredits = &count
				return q, nil
			}), cfg)
			e.now = func() time.Time { return now }
			e.refreshQuota(t.Context())
			now = now.Add(time.Minute)
			used, fiveEnd = 0, now.Add(5*time.Hour)
			if tc == "known redemption" {
				s := e.states["a"]
				s.resetRefresh++
				s.resetConfirmation = &resetConfirmation{member: cred.warmupMemberKey(), digest: tokenDigest(cred), redeemedAt: now.Add(-time.Second)}
				e.states["a"] = s
			}
			if tc == "credit count fell" {
				credits--
			}
			e.refreshQuota(t.Context())
			assertEarlyRefillCount(t, e, now, 0, 0)
			now = now.Add(time.Minute)
			switch tc {
			case "error":
				fail = true
			case "stale replay":
				replay = true
			case "replacement":
				cred.AccessToken = testMemberToken("acct", "another-member", "token")
				h.raw, _ = json.Marshal(cred)
			case "plan change":
				plan = "business"
			case "stamp change":
				h.entries[0].ModTime = now
			case "unhealthy poll":
				denied = true
			case "ambiguous window":
				ambiguous = true
			case "sign-in":
				s := e.states["a"]
				s.RoutingStatus = "sign_in"
				e.states["a"] = s
			case "transient dip":
				used = 40
			}
			e.refreshQuota(t.Context())
			if tc == "standard" {
				assertEarlyRefillCount(t, e, now, 0, 1)
			} else {
				assertEarlyRefillCount(t, e, now, 0, 0)
			}
			if tc == "error" || tc == "stale replay" || tc == "known redemption" || tc == "credit count fell" || tc == "replacement" {
				fail, replay = false, false
				for i := 0; i < 2; i++ {
					now = now.Add(time.Minute)
					e.refreshQuota(t.Context())
				}
				assertEarlyRefillCount(t, e, now, 0, 0)
			}
		})
	}
}
