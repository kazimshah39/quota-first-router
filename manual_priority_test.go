//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func manualFixture(t *testing.T) (*engine, *time.Time, priorityAction) {
	t.Helper()
	cfg, _ := decodeConfig(nil)
	cfg.WarmupDirectory = provisionWarmupState(t)
	h := &fakeHost{}
	cred := credential{Type: "codex", AccountID: "team", AccessToken: testMemberToken("team", "user", "one")}
	h.raw, _ = json.Marshal(cred)
	now := testNow
	e := newEngine(h, nil, cfg)
	e.now = func() time.Time { return now }
	e.openPriority()
	t.Cleanup(e.closePriority)
	s := readyState(90, 15)
	s.Index = "index"
	s.routingConfirmed = true
	q := s.Snapshot
	q.warmupAccountKey = cred.warmupMemberKey()
	q.tokenDigest = tokenDigest(cred)
	q.warmupFiveHourReported, q.warmupAbsoluteReset = true, true
	q.weeklyPriorityWindow = &q.Weekly
	s.priorityKey = e.nextPriorityKey(accountState{}, s, now)
	e.states["d"] = s
	a := readyState(20, 50)
	a.Snapshot.Weekly.ResetsAt = ptrTime(now.Add(4 * time.Hour))
	a.Snapshot.weeklyPriorityWindow = &a.Snapshot.Weekly
	e.states["a"] = a
	v := e.monitor()
	if v.ManualPriority["codex"] == nil || v.Accounts[1].PriorityKey == "" {
		t.Fatal("missing action")
	}
	return e, &now, priorityAction{Provider: "codex", Action: "set", Index: s.Index, Revision: v.ManualPriority["codex"].Revision, Key: v.Accounts[1].PriorityKey}
}

func TestManualPriorityAfterPoll(t *testing.T) {
	e, now, action := manualFixture(t)
	*now = now.Add(time.Minute)
	s := e.states["d"]
	q := *s.Snapshot
	five := *q.FiveHour
	five.Utilization = ptrFloat(26)
	q.ReadAt, q.FiveHour = *now, &five
	s.Snapshot = &q
	s.priorityKey = e.nextPriorityKey(e.states["d"], s, *now)
	e.states["d"] = s
	if status, code := e.changePriority(action); status != 200 {
		t.Fatalf("same window after poll: %d %s", status, code)
	}
}

func TestManualPriorityStaleCard(t *testing.T) {
	for _, reason := range []string{"member", "token", "refill", "window", "idle", "hold", "sign_in", "free", "exhausted", "ambiguous", "stale", "duplicate", "redeemed", "reload"} {
		t.Run(reason, func(t *testing.T) {
			e, now, action := manualFixture(t)
			prev := e.states["d"]
			*now = now.Add(time.Minute)
			s := prev
			q := *prev.Snapshot
			five := *q.FiveHour
			q.ReadAt, q.FiveHour = *now, &five
			s.Snapshot = &q
			switch reason {
			case "token", "member":
				user := "user"
				if reason == "member" {
					user = "new"
				}
				cred := credential{Type: "codex", AccountID: "team", AccessToken: testMemberToken("team", user, "rotated")}
				e.host.(*fakeHost).raw, _ = json.Marshal(cred)
				q.warmupAccountKey, q.tokenDigest = cred.warmupMemberKey(), tokenDigest(cred)
			case "refill":
				five.Utilization = ptrFloat(0)
			case "window":
				five.ResetsAt = ptrTime(now.Add(4 * time.Hour))
			case "idle":
				s.WarmupWindow.idleSince = testNow
			case "hold":
				s.RoutingStatus = "cooldown"
			case "sign_in":
				s.RoutingStatus = "sign_in"
			case "free":
				q.PlanType = "Free"
			case "exhausted":
				q.Weekly.Utilization = ptrFloat(100)
			case "ambiguous":
				q.ambiguous = true
			case "stale":
				*now = now.Add(e.cfg.MaxAge)
			case "duplicate":
				other := s
				other.Index = "duplicate"
				e.states["other"] = other
			case "redeemed":
				e.scheduleResetRefresh(resetTicket{id: "d", index: s.Index, member: q.warmupAccountKey}, nil)
				prev = e.states["d"]
			case "reload":
				e.closePriority()
				e.openPriority()
			}
			s.priorityKey = e.nextPriorityKey(prev, s, *now)
			e.states["d"] = s
			if status, _ := e.changePriority(action); status != 409 || e.manual.choice.ID != "" {
				t.Fatalf("accepted stale card: %d", status)
			}
		})
	}
}

func TestManualPriorityAdmission(t *testing.T) {
	e, _, action := manualFixture(t)
	p := &pluginRuntime{host: e.host}
	p.active.Store(e)
	post := func(body []byte, method, content string) int {
		return p.management(pluginapi.ManagementRequest{Path: manualPriorityPath, Method: method, Headers: http.Header{"Content-Type": {content}}, Body: body}).StatusCode
	}
	raw, _ := json.Marshal(action)
	if post(raw, "GET", "application/json") != 405 || post(raw, "POST", "text/plain") != 400 || post([]byte(`{"provider":"codex","action":"clear","revision":"bad","extra":true}`), "POST", "application/json") != 400 {
		t.Fatal("invalid request")
	}
	stale := action
	stale.Key += "invalid"
	if status, _ := e.changePriority(stale); status != 409 {
		t.Fatal("stale quota accepted")
	}
	var wg sync.WaitGroup
	results := make(chan int, 2)
	for range 2 {
		wg.Go(func() { results <- post(raw, "POST", "application/json") })
	}
	wg.Wait()
	if a, b := <-results, <-results; a+b != 609 {
		t.Fatal(a, b)
	}
	r := fixtureRequest()
	r.Candidates = append(r.Candidates[:1], r.Candidates[2])
	d := e.states["d"]
	r.Candidates[1].Attributes = map[string]string{"qfr_member": d.Snapshot.warmupAccountKey}
	want := func(id, reason string) {
		t.Helper()
		if e.pick(r).AuthID != id || e.last.Reason != reason {
			t.Fatalf("wanted %s %s got %+v", id, reason, e.last)
		}
	}
	want("d", "manual_priority")
	r.Options.Metadata = map[string]any{"pinned_auth_id": "a"}
	if got := e.pick(r); got.AuthID != "a" {
		t.Fatalf("manual priority overrode pin: %+v", got)
	}
	r.Options.Metadata = nil
	r.Candidates[1].Attributes["qfr_member"] = warmupMemberKey("team", "other")
	want("a", "smart_reset")
	r.Candidates[1].Attributes["qfr_member"] = d.Snapshot.warmupAccountKey
	d.Snapshot.Models = map[string][]quotaWindow{"alias": {{Utilization: ptrFloat(100)}}}
	r.Candidates[1].Attributes["qfr_model"] = "alias"
	want("a", "smart_reset")
	delete(r.Candidates[1].Attributes, "qfr_model")
	d.LastError = "quota_http_503"
	e.states["d"] = d
	e.reconcilePriority("d")
	want("a", "smart_reset")
	if !e.monitor().ManualPriority["codex"].Paused {
		t.Fatal("temporary error removed choice")
	}
	d.LastError = ""
	e.states["d"] = d
	want("d", "manual_priority")
	data, _ := json.Marshal(e.monitor())
	if strings.Contains(string(data), d.Snapshot.warmupAccountKey) || strings.Contains(string(data), d.Snapshot.tokenDigest) {
		t.Fatal("identity leak")
	}
}

func TestManualPriorityTerminalConditions(t *testing.T) {
	for _, reason := range []string{"five", "week", "replacement", "disabled", "free", "sign_in", "idle_again", "refill", "deadline", "index"} {
		t.Run(reason, func(t *testing.T) {
			e, now, a := manualFixture(t)
			if status, _ := e.changePriority(a); status != 200 {
				t.Fatal(status)
			}
			d := e.states["d"]
			switch reason {
			case "five":
				d.Snapshot.FiveHour.Utilization = ptrFloat(100)
			case "week":
				d.Snapshot.Weekly.Utilization = ptrFloat(100)
			case "replacement":
				d.Snapshot.warmupAccountKey = warmupMemberKey("team", "other")
			case "index":
				d.Index = "changed"
			case "free":
				d.Snapshot.PlanType = "Free"
			case "sign_in":
				d.RoutingStatus = "sign_in"
			case "idle_again":
				d.WarmupWindow.idleSince = *now
			case "refill":
				d.Snapshot.FiveHour.ResetsAt = ptrTime(now.Add(4 * time.Hour))
			case "deadline":
				*now = *d.Snapshot.FiveHour.ResetsAt
			}
			e.states["d"] = d
			if reason == "disabled" {
				delete(e.states, "d")
			}
			if e.preferredLocked(*now) != "" {
				t.Fatal("stale preference still used")
			}
			e.reconcilePriority("")
			e.closePriority()
			e.openPriority()
			if v := e.monitor().ManualPriority["codex"]; v == nil || v.Index != "" || e.manual.choice.ID != "" {
				t.Fatal("restored after", reason)
			}
		})
	}
}

func TestManualPriorityIdleThenFixed(t *testing.T) {
	e, now, a := manualFixture(t)
	d := e.states["d"]
	q := d.Snapshot
	q.FiveHour.Utilization = ptrFloat(0)
	observe := func(at, end time.Time) {
		*now = at
		copy := *q
		five := *q.FiveHour
		copy.FiveHour = &five
		q = &copy
		d.Snapshot = q
		q.ReadAt = at
		q.FiveHour.ResetsAt = ptrTime(end)
		d.WarmupWindow.observe(*q, at, 2*time.Minute)
		d.priorityKey = e.nextPriorityKey(e.states["d"], d, at)
		e.states["d"] = d
		e.reconcilePriority("d")
	}
	observe(testNow, testNow.Add(warmupWindow))
	if e.monitor().Accounts[1].PriorityKey != "" {
		t.Fatal("single sliding sample")
	}
	observe(testNow.Add(time.Minute), testNow.Add(warmupWindow+time.Minute))
	a.Key = e.monitor().Accounts[1].PriorityKey
	observe(now.Add(time.Minute), now.Add(warmupWindow+time.Minute))
	if status, _ := e.changePriority(a); status != 200 {
		t.Fatal(status)
	}
	observe(now.Add(time.Minute), now.Add(warmupWindow+time.Minute))
	if e.preferredLocked(*now) != "d" || e.monitor().ManualPriority["codex"].Until != nil {
		t.Fatal("idle horizon became a deadline")
	}
	fixed := now.Add(warmupWindow + 10*time.Second)
	observe(now.Add(time.Minute), fixed)
	observe(now.Add(time.Minute), fixed)
	e.closePriority()
	e.openPriority()
	if v := e.monitor().ManualPriority["codex"]; v == nil || v.Until == nil || !v.Until.Equal(fixed) || v.Paused {
		t.Fatalf("lost active deadline %+v", v)
	}
	observe(now.Add(time.Minute), fixed.Add(2*time.Second))
	if !e.manual.choice.Until.Equal(fixed) {
		t.Fatal("jitter extended deadline")
	}
}

func TestManualPriorityRedeemed(t *testing.T) {
	e, _, a := manualFixture(t)
	if status, _ := e.changePriority(a); status != 200 {
		t.Fatal(status)
	}
	ticket := resetTicket{id: "d", index: a.Index, member: "other"}
	e.endRedeemedPriority(ticket)
	if e.manual.choice.ID != "d" {
		t.Fatal("unrelated redemption")
	}
	ticket.member = e.manual.choice.Member
	e.endRedeemedPriority(ticket)
	if e.manual.choice.ID != "" {
		t.Fatal("redeemed preference survived")
	}
}

func TestManualPriorityStructuredLimit(t *testing.T) {
	for _, minutes := range []int{300, 10080} {
		e, now, a := manualFixture(t)
		if status, _ := e.changePriority(a); status != 200 {
			t.Fatal(status)
		}
		until := e.manual.choice.Until
		if minutes == 10080 {
			until = *e.states["d"].Snapshot.Weekly.ResetsAt
		}
		body := fmt.Sprintf(`{"error":{"type":"usage_limit_reached","limit_window_minutes":%d,"resets_at":%d}}`, minutes, until.Unix())
		e.priorityFailure("d", "index", now.Add(-time.Minute), body)
		e.priorityFailure("d", "wrong", *now, body)
		e.priorityFailure("d", "index", *now, strings.Replace(body, "usage_limit_reached", "rate_limit_exceeded", 1))
		e.priorityFailure("d", "index", *now, strings.Replace(body, `"type":`, `"scope":"model","type":`, 1))
		if e.manual.choice.ID == "" {
			t.Fatal("unrelated failure removed choice")
		}
		e.priorityFailure("d", "index", *now, body)
		if e.manual.choice.ID != "" {
			t.Fatal("matching 429 retained choice")
		}
	}
}

func TestManualPriorityStartupRoster(t *testing.T) {
	for _, outcome := range []string{"removal", "replacement", "expiry", "grace", "disabled", "index", "clear"} {
		t.Run(outcome, func(t *testing.T) {
			e, now, action := manualFixture(t)
			if status, _ := e.changePriority(action); status != 200 {
				t.Fatal(status)
			}
			original := e.manual.choice
			state := e.states["d"]
			e.closePriority()
			e.states = make(map[string]accountState)
			e.openPriority()
			h := e.host.(*fakeHost)
			e.fetcher = &fakeFetcher{plan: "plus"}
			// Disk-style rows may have neither field or just one of them.
			for _, entries := range [][]pluginapi.HostAuthFileEntry{
				nil,
				{{Provider: "codex"}},
				{{ID: "d", Provider: "codex"}},
				{{AuthIndex: "index", Provider: "codex"}},
				{{ID: "other", AuthIndex: "other", Provider: "codex"}},
			} {
				h.entries = entries
				e.refreshQuota(t.Context())
				if e.manual.choice != original || e.preferredLocked(*now) != "" {
					t.Fatal("incomplete roster lost or used restored choice")
				}
			}
			switch outcome {
			case "grace":
				*now = now.Add(2 * time.Minute)
				e.refreshQuota(t.Context())
			case "expiry":
				*now = original.Until
				e.refreshQuota(t.Context())
			case "disabled", "index":
				entry := pluginapi.HostAuthFileEntry{ID: "d", AuthIndex: "index", Provider: "codex"}
				if outcome == "disabled" {
					entry.Disabled = true
				} else {
					entry.AuthIndex = "replacement"
				}
				h.entries = []pluginapi.HostAuthFileEntry{entry}
				e.refreshQuota(t.Context())
			case "clear":
				if status, _ := e.changePriority(priorityAction{Provider: "codex", Action: "clear", Revision: e.manual.revision}); status != 200 {
					t.Fatal(status)
				}
			default:
				// The fresh matching quota proves the original allowance before
				// a later removal or replacement is considered authoritative.
				clear(e.states)
				state.Snapshot.ReadAt = *now
				e.states["d"] = state
				e.reconcilePriority("d")
				if e.preferredLocked(*now) != "d" || e.manual.choice != original {
					t.Fatal("matching allowance did not resume unchanged")
				}
				if outcome == "removal" {
					h.entries = nil
					e.refreshQuota(t.Context())
				} else {
					state.Snapshot.warmupAccountKey = warmupMemberKey("team", "replacement")
					e.states["d"] = state
					e.reconcilePriority("d")
				}
			}
			if e.manual.choice.ID != "" {
				t.Fatal("terminal condition retained choice", outcome)
			}
		})
	}
}

func TestManualPriorityStartupUnknownAllowance(t *testing.T) {
	e, now, action := manualFixture(t)
	if status, _ := e.changePriority(action); status != 200 {
		t.Fatal(status)
	}
	original, state := e.manual.choice, e.states["d"]
	e.closePriority()
	clear(e.states)
	e.openPriority()
	e.reconcilePriorityRoster(nil)
	state.Snapshot.warmupAbsoluteReset = false
	e.states["d"] = state
	e.reconcilePriority("d")
	delete(e.states, "d")
	e.reconcilePriorityRoster(nil)
	if e.manual.choice != original || e.manual.seen || e.preferredLocked(*now) != "" {
		t.Fatal("unknown window ended startup grace")
	}
	*now = now.Add(2 * time.Minute)
	e.reconcilePriorityRoster(nil)
	if e.manual.choice.ID != "" {
		t.Fatal("unknown window extended grace")
	}
}

func TestManualPriorityStorageAndReplacement(t *testing.T) {
	e, _, a := manualFixture(t)
	other := newEngine(nil, nil, e.cfg)
	other.openPriority()
	defer other.closePriority()
	if other.monitor().ManualPriority != nil {
		t.Fatal("concurrent writer")
	}
	h := e.host.(*fakeHost)
	raw := h.raw
	h.raw, _ = json.Marshal(credential{Type: "codex", AccountID: "team", AccessToken: testMemberToken("team", "other", "new")})
	if status, _ := e.changePriority(a); status != 409 {
		t.Fatal("replaced member")
	}
	h.raw = raw
	if status, _ := e.changePriority(a); status != 200 {
		t.Fatal(status)
	}
	file := filepath.Join(e.cfg.WarmupDirectory, priorityFile)
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("private storage", err)
	}
	e.closePriority()
	if err := os.WriteFile(file, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	e.openPriority()
	if e.monitor().ManualPriority != nil {
		t.Fatal("invalid priority file accepted")
	}
}
