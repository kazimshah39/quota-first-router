package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const startupTestID = "private@example.test.json"

func startupFixture(t *testing.T, dir string, c credential) *engine {
	t.Helper()
	cfg, err := decodeConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.WarmupDirectory = dir
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{entries: []pluginapi.HostAuthFileEntry{{ID: startupTestID, AuthIndex: "one", Provider: "codex"}}, raw: raw}
	e := newEngine(host, nil, cfg)
	e.now = func() time.Time { return testNow }
	e.openPriority()
	if e.manual.root == nil {
		t.Fatal("private state unavailable")
	}
	t.Cleanup(e.closePriority)
	e.loadRestrictions()
	return e
}

func startupTestCredential(user, token string) credential {
	return credential{Type: "codex", AccountID: "team", AccessToken: testMemberToken("team", user, token)}
}

func startupTestState(c credential, free bool) accountState {
	s := readyState(2, 100)
	s.Index = "one"
	q := s.Snapshot
	q.warmupAccountKey, q.tokenDigest = c.warmupMemberKey(), tokenDigest(c)
	q.recoveryFive = &quotaReading{Used: 100, End: q.FiveHour.ResetsAt.Unix()}
	if free {
		q.PlanType = "free"
	}
	return s
}

func startupTestRequest(c credential) pluginapi.SchedulerPickRequest {
	return pluginapi.SchedulerPickRequest{Provider: "codex", Candidates: []pluginapi.SchedulerAuthCandidate{{
		ID: startupTestID, Provider: "codex", Attributes: map[string]string{"qfr_member": c.warmupMemberKey()},
	}}}
}

type startupTestFetcher func(credential) (quotaSnapshot, error)

func (f startupTestFetcher) Fetch(_ context.Context, c credential) (quotaSnapshot, error) {
	return f(c)
}

func TestStartupRestrictionRoundTrip(t *testing.T) {
	requirePrivateState(t)
	for _, want := range []string{"exhausted", "free_plan_excluded"} {
		t.Run(want, func(t *testing.T) {
			dir := t.TempDir()
			c := startupTestCredential("user", "original")
			e := startupFixture(t, dir, c)
			e.states[startupTestID] = startupTestState(c, want == "free_plan_excluded")
			e.saveRestrictions()
			path := filepath.Join(dir, startupFile)
			before, err := os.Stat(path)
			if err != nil || !warmupPrivateMode(before.Mode(), false) {
				t.Fatalf("private restrictions file: %v", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil || strings.Contains(string(raw), startupTestID) || strings.Contains(string(raw), c.AccessToken) {
				t.Fatal("restriction leaked raw credential information")
			}
			e.saveRestrictions()
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("unchanged restrictions were replaced")
			}
			e.closePriority()

			fresh := startupFixture(t, dir, c)
			req := startupTestRequest(c)
			if p := fresh.pick(req); p.Handled || len(p.ExcludeCandidates) != 0 {
				t.Fatal("unverified disk record influenced routing")
			}
			fresh.fetcher = startupTestFetcher(func(credential) (quotaSnapshot, error) {
				p := fresh.pick(req)
				if !p.Handled || !p.Reject || p.AuthID != "" || len(p.ExcludeCandidates) != 1 || p.ExcludeCandidates[0] != startupTestID || fresh.last.Candidates[0].Reason != want {
					t.Fatalf("while polling: %+v, decision: %+v", p, fresh.last)
				}
				if fresh.last.Candidates[0].Reset != nil || fresh.states[startupTestID].Snapshot != nil {
					t.Fatal("startup record supplied a snapshot or reset")
				}
				for _, member := range []string{"", "?", startupTestCredential("other", "original").warmupMemberKey()} {
					req.Candidates[0].Attributes["qfr_member"] = member
					if p := fresh.pick(req); p.Handled || len(p.ExcludeCandidates) != 0 {
						t.Fatalf("non-matching host binding %q: %+v", member, p)
					}
				}
				req.Candidates[0].Attributes["qfr_member"] = c.warmupMemberKey()
				req.Candidates[0].Attributes["qfr_trial"] = "1"
				if p := fresh.pick(req); p.Handled || len(p.ExcludeCandidates) != 0 {
					t.Fatalf("startup restriction affected trial: %+v", p)
				}
				delete(req.Candidates[0].Attributes, "qfr_trial")
				req.Options.Metadata = map[string]any{"pinned_auth_id": startupTestID}
				if p := fresh.pick(req); p.Handled || len(p.ExcludeCandidates) != 0 {
					t.Fatalf("startup restriction affected pin: %+v", p)
				}
				req.Options.Metadata = nil
				ready := *readyState(20, 5).Snapshot
				ready.warmupAccountKey, ready.Identity, ready.PlanType = c.warmupMemberKey(), c.identity(), "plus"
				return ready, nil
			})
			fresh.refreshQuota(t.Context())
			if p := fresh.pick(req); !p.Handled || p.AuthID != startupTestID || len(p.ExcludeCandidates) != 0 {
				t.Fatalf("fresh ready snapshot was not authoritative: %+v", p)
			}
			if got := fresh.startup.reason(req.Candidates[0], testNow); got != "" {
				t.Fatalf("snapshot refresh did not invalidate %q", got)
			}
			raw, err = os.ReadFile(path)
			if err != nil || string(raw) != "{}" {
				t.Fatalf("obsolete restriction survived successful refresh: %s, %v", raw, err)
			}
		})
	}
}

func TestStartupRestrictionCredentialChanges(t *testing.T) {
	requirePrivateState(t)
	for _, name := range []string{"different member", "rotated token", "different index", "removed", "unreadable", "credential write", "unauthorized"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			c := startupTestCredential("user", "original")
			e := startupFixture(t, dir, c)
			e.states[startupTestID] = startupTestState(c, true)
			e.saveRestrictions()
			e.closePriority()

			switch name {
			case "different member":
				c = startupTestCredential("other", "original")
			case "rotated token":
				c = startupTestCredential("user", "rotated")
			}
			fresh := startupFixture(t, dir, c)
			h := fresh.host.(*fakeHost)
			switch name {
			case "different index":
				h.entries[0].AuthIndex = "two"
			case "removed":
				h.entries = nil
			case "unreadable":
				h.raw = json.RawMessage(`{"broken":`)
			}
			fresh.fetcher = startupTestFetcher(func(credential) (quotaSnapshot, error) {
				if name == "unauthorized" {
					return quotaSnapshot{}, &quotaError{code: "quota_http_401"}
				}
				return quotaSnapshot{}, errors.New("synthetic transport failure")
			})
			req := startupTestRequest(c)
			if name == "credential write" {
				fresh.refreshQuota(t.Context())
				if p := fresh.pick(req); len(p.ExcludeCandidates) != 1 {
					t.Fatalf("transport failure lost valid restriction: %+v", p)
				}
				h.entries[0].ModTime = testNow.Add(time.Second)
			}
			fresh.refreshQuota(t.Context())
			if name == "removed" {
				fresh.now = func() time.Time { return testNow.Add(2 * time.Minute) }
				fresh.refreshQuota(t.Context())
			}
			if p := fresh.pick(req); p.Handled || len(p.ExcludeCandidates) != 0 {
				t.Fatalf("obsolete restriction influenced scheduling: %+v", p)
			}
			raw, err := os.ReadFile(filepath.Join(dir, startupFile))
			if err != nil || string(raw) != "{}" {
				t.Fatalf("obsolete restriction persisted: %s, %v", raw, err)
			}
		})
	}
}

func TestStartupRestrictionIncompleteRosterGrace(t *testing.T) {
	requirePrivateState(t)
	for _, outcome := range []string{"verified", "grace", "expiry", "disabled", "index"} {
		t.Run(outcome, func(t *testing.T) {
			c := startupTestCredential("user", "original")
			dir := t.TempDir()
			e := startupFixture(t, dir, c)
			e.states[startupTestID] = startupTestState(c, true)
			e.saveRestrictions()
			e.closePriority()
			fresh := startupFixture(t, dir, c)
			now := testNow
			fresh.now = func() time.Time { return now }
			h := fresh.host.(*fakeHost)
			fresh.fetcher = startupTestFetcher(func(credential) (quotaSnapshot, error) {
				return quotaSnapshot{}, errors.New("offline")
			})
			key := startupAuthKey(startupTestID)
			original := fresh.startup.pending[key]
			for _, entries := range [][]pluginapi.HostAuthFileEntry{
				nil,
				{{Provider: "codex"}},
				{{ID: startupTestID, Provider: "codex"}},
				{{AuthIndex: "one", Provider: "codex"}},
				{{ID: "other", AuthIndex: "other", Provider: "codex"}},
			} {
				h.entries = entries
				fresh.refreshQuota(t.Context())
				if fresh.startup.pending[key] != original || fresh.pick(startupTestRequest(c)).Handled {
					t.Fatal("pending evidence lost or used before verification")
				}
			}
			switch outcome {
			case "verified":
				h.entries = []pluginapi.HostAuthFileEntry{{ID: startupTestID, AuthIndex: "one", Provider: "codex"}}
			case "grace":
				now = now.Add(2 * time.Minute)
			case "expiry":
				fresh.startup.maxAge = time.Minute
				now = now.Add(time.Minute)
			case "disabled":
				h.entries = []pluginapi.HostAuthFileEntry{{ID: startupTestID, AuthIndex: "one", Provider: "codex", Disabled: true}}
			case "index":
				h.entries = []pluginapi.HostAuthFileEntry{{ID: startupTestID, AuthIndex: "two", Provider: "codex"}}
			}
			fresh.refreshQuota(t.Context())
			_, pending := fresh.startup.pending[key]
			active, verified := fresh.startup.active[key]
			if pending || verified != (outcome == "verified") || verified && active != original {
				t.Fatalf("unexpected pending/active: %v %v", pending, verified)
			}
		})
	}
}

func TestStartupRestrictionEvidenceAndExpiry(t *testing.T) {
	var zero startupRestrictions
	c := startupTestCredential("user", "original")
	candidate := startupTestRequest(c).Candidates[0]
	if zero.reason(candidate, testNow) != "" {
		t.Fatal("zero state restricted an account")
	}
	for _, tc := range []struct {
		name   string
		change func(*quotaSnapshot)
		at     time.Time
	}{
		{"model only", func(q *quotaSnapshot) {
			q.recoveryFive = nil
			q.Models = map[string][]quotaWindow{"gpt": {*q.FiveHour}}
		}, testNow},
		{"ambiguous", func(q *quotaSnapshot) { q.ambiguous = true }, testNow},
		{"undated", func(q *quotaSnapshot) { q.recoveryFive.End = 0 }, testNow},
		{"far reset", func(q *quotaSnapshot) { q.recoveryFive.End = testNow.Add(6 * time.Hour).Unix() }, testNow},
		{"clock backwards", func(q *quotaSnapshot) { q.ReadAt = testNow.Add(time.Second) }, testNow},
		{"window elapsed", func(*quotaSnapshot) {}, testNow.Add(2 * time.Minute)},
		{"plan stale", func(q *quotaSnapshot) { q.PlanType = "free" }, testNow.Add(startupTTL)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startupTestState(c, false)
			tc.change(s.Snapshot)
			if _, ok := buildStartupRestriction(s, tc.at, time.Hour); ok {
				t.Fatal("unsupported evidence persisted")
			}
		})
	}
	r, ok := buildStartupRestriction(startupTestState(c, false), testNow, time.Hour)
	if !ok {
		t.Fatal("standard quota window was not recorded")
	}
	s := startupRestrictions{maxAge: time.Hour, active: map[string]startupRestriction{startupAuthKey(candidate.ID): r}}
	if s.reason(candidate, r.ResetAt.Add(-time.Second)) != "exhausted" || s.reason(candidate, r.ResetAt) != "" || s.reason(candidate, testNow.Add(-time.Second)) != "" {
		t.Fatal("record was used outside its observed reset period")
	}
	s.maxAge = time.Minute
	if s.reason(candidate, testNow.Add(time.Minute)) != "" {
		t.Fatal("record outlived max_age")
	}
}

func TestStartupRestrictionPrivateBoundedState(t *testing.T) {
	requirePrivateState(t)
	c := startupTestCredential("user", "original")
	for _, name := range []string{"bad JSON", "positive state", "oversized", "symlink", "too many"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, startupFile)
			content := "{"
			switch name {
			case "positive state":
				r, _ := buildStartupRestriction(startupTestState(c, true), testNow, time.Hour)
				r.Reason = "ready"
				data, err := json.Marshal(map[string]startupRestriction{startupAuthKey(startupTestID): r})
				if err != nil {
					t.Fatal(err)
				}
				content = string(data)
			case "oversized":
				content = "{}" + strings.Repeat(" ", startupBytes)
			case "too many":
				data := make(map[string]startupRestriction)
				r, _ := buildStartupRestriction(startupTestState(c, true), testNow, time.Hour)
				for i := range startupLimit + 1 {
					data[startupAuthKey(fmt.Sprint(i))] = r
				}
				raw, err := json.Marshal(data)
				if err != nil {
					t.Fatal(err)
				}
				content = string(raw)
			case "symlink":
				target := filepath.Join(t.TempDir(), "untouched")
				if err := os.WriteFile(target, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Skipf("cannot create test symlink: %v", err)
				}
				path = target
				content = "{}"
			}
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			e := startupFixture(t, dir, c)
			if len(e.startup.pending)+len(e.startup.active) != 0 {
				t.Fatal("unsafe file contributed a restriction")
			}
			e.saveRestrictions()
			if raw, err := os.ReadFile(path); err != nil || string(raw) != "{}" {
				t.Fatalf("invalid file was not cleared or symlink target changed: %v", err)
			}
		})
	}
}
