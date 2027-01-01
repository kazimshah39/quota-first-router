package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type claudeHost struct {
	mu      sync.Mutex
	entries []pluginapi.HostAuthFileEntry
	files   map[string]claudeCredential // by auth index
	getErr  error
	logs    []map[string]string
}

func (h *claudeHost) List() ([]pluginapi.HostAuthFileEntry, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.entries), nil
}

func (h *claudeHost) Get(index string) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.getErr != nil {
		return nil, h.getErr
	}
	return json.Marshal(h.files[index])
}

func (h *claudeHost) log(fields map[string]string) { h.logs = append(h.logs, fields) }

// A new token or account rewrites the file, which changes its roster stamp.
func (h *claudeHost) write(id string, change func(*claudeCredential)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.entries {
		if h.entries[i].ID != id {
			continue
		}
		cred := h.files[h.entries[i].AuthIndex]
		change(&cred)
		h.files[h.entries[i].AuthIndex] = cred
		h.entries[i].ModTime = h.entries[i].ModTime.Add(time.Second)
	}
}

type claudeFake struct {
	mu     sync.Mutex
	bodies map[string]string // by account UUID
	err    error
	calls  []string
	before func() // runs while the request is in flight
}

func (f *claudeFake) Fetch(_ context.Context, c claudeCredential) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c.AccountUUID)
	body, err, before := f.bodies[c.AccountUUID], f.err, f.before
	f.before = nil
	f.mu.Unlock()
	if before != nil {
		before()
	}
	return []byte(body), err
}

type claudeSetup struct {
	five, weekly           float64
	fiveReset, weeklyReset time.Duration // zero means null
	extra                  string
}

func claudeUsage(now time.Time, s claudeSetup) string {
	window := func(used float64, in time.Duration) string {
		reset := "null"
		if in != 0 {
			reset = strconv.Quote(now.Add(in).Format(time.RFC3339Nano))
		}
		return fmt.Sprintf(`{"utilization":%v,"resets_at":%s}`, used, reset)
	}
	return `{"five_hour":` + window(s.five, s.fiveReset) + `,"seven_day":` + window(s.weekly, s.weeklyReset) + s.extra + `}`
}

type claudeFixture struct {
	t     *testing.T
	e     *engine
	host  *claudeHost
	fetch *claudeFake
	now   time.Time
}

// Three logins whose weekly quota resets in the order b, c, a.
func newClaudeFixture(t *testing.T) *claudeFixture {
	t.Helper()
	f := &claudeFixture{t: t, now: testNow, host: &claudeHost{files: map[string]claudeCredential{}}, fetch: &claudeFake{bodies: map[string]string{}}}
	for i, id := range []string{"a", "b", "c"} {
		index := "i-" + id
		f.host.entries = append(f.host.entries, pluginapi.HostAuthFileEntry{ID: id, AuthIndex: index, Provider: "claude", Email: id + "@example.test", Priority: 30 - i, ModTime: testNow})
		f.host.files[index] = claudeCredential{Type: "claude", AccessToken: "token-" + id, AccountUUID: "uuid-" + id, Organization: "org-" + id, OrganizationType: "claude_max"}
	}
	for id, days := range map[string]int{"a": 5, "b": 1, "c": 3} {
		f.fetch.bodies["uuid-"+id] = claudeUsage(testNow, claudeSetup{five: 10, weekly: 20, fiveReset: 2 * time.Hour, weeklyReset: time.Duration(days) * 24 * time.Hour})
	}
	cfg, err := decodeConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	f.e = newEngine(f.host, &fakeFetcher{}, cfg)
	f.e.now = func() time.Time { return f.now }
	f.e.claude.fetcher = f.fetch
	return f
}

func (f *claudeFixture) refresh() { f.e.claude.refresh(context.Background()) }

// later moves the clock and lets every login be polled again.
func (f *claudeFixture) later(d time.Duration) {
	f.now = f.now.Add(d)
	f.e.claude.mu.Lock()
	for _, a := range f.e.claude.accounts {
		a.nextRefresh = time.Time{}
	}
	f.e.claude.mu.Unlock()
}

func (f *claudeFixture) body(id string, s claudeSetup) {
	f.fetch.bodies["uuid-"+id] = claudeUsage(f.now, s)
}

func claudeRequest(ids ...string) pluginapi.SchedulerPickRequest {
	req := pluginapi.SchedulerPickRequest{Provider: "claude", Providers: []string{"claude"}, Model: "claude-sonnet-4-5-20250929"}
	for _, id := range ids {
		req.Candidates = append(req.Candidates, pluginapi.SchedulerAuthCandidate{ID: id, Provider: "claude"})
	}
	return req
}

func (f *claudeFixture) pick(req pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, decision) {
	f.t.Helper()
	response := f.e.pick(req)
	if response.Reject {
		f.t.Fatal("Claude must never be rejected")
	}
	if len(req.Candidates) > 0 && len(response.ExcludeCandidates) >= len(req.Candidates) {
		f.t.Fatal("every offered Claude login excluded", response.ExcludeCandidates)
	}
	return response, f.e.observations.snapshot().Decisions[0].Decision
}

func (f *claudeFixture) want(id, reason string, req pluginapi.SchedulerPickRequest) {
	f.t.Helper()
	response, d := f.pick(req)
	if response.AuthID != id || response.Handled != (id != "") || d.Reason != reason {
		f.t.Fatalf("got %q %q, want %q %q (%+v)", response.AuthID, d.Reason, id, reason, d.Candidates)
	}
}

type claudeLimit struct {
	used   float64 // fraction
	reset  time.Duration
	status string
}

func (f *claudeFixture) headers(windows map[string]claudeLimit) http.Header {
	h := http.Header{"Set-Cookie": {"secret"}}
	for name, w := range windows {
		prefix := "Anthropic-Ratelimit-Unified-" + name + "-"
		h[prefix+"Utilization"] = []string{strconv.FormatFloat(w.used, 'f', -1, 64)}
		h[prefix+"Reset"] = []string{strconv.FormatInt(f.now.Add(w.reset).Unix(), 10)}
		if w.status != "" {
			h[prefix+"Status"] = []string{w.status}
		}
	}
	return h
}

func (f *claudeFixture) usage(id string, windows map[string]claudeLimit) {
	f.e.claude.handleUsage(pluginapi.UsageRecord{Provider: "claude", AuthID: id, AuthIndex: "i-" + id, Model: "claude-sonnet-4-5-20250929", RequestedAt: f.now, ResponseHeaders: f.headers(windows)})
}

func (f *claudeFixture) row(id string) monitorAccount {
	f.t.Helper()
	for _, row := range f.e.monitor().Accounts {
		if row.ID == id {
			return row
		}
	}
	f.t.Fatal("no row", id)
	return monitorAccount{}
}

func (f *claudeFixture) used(id string) (float64, float64) {
	q := f.row(id).Quota
	return *q.FiveHour.Utilization, *q.Weekly.Utilization
}

func TestClaudeUsageParsing(t *testing.T) {
	now := testNow
	r, err := parseClaudeUsage([]byte(claudeUsage(now, claudeSetup{five: 0, weekly: 61, weeklyReset: 48 * time.Hour,
		extra: `,"seven_day_opus":{"utilization":100,"resets_at":"` + now.Add(time.Hour).Format(time.RFC3339) + `"},"seven_day_sonnet":null`})), now)
	if err != nil || r.five == nil || !r.five.reset.IsZero() || r.weekly.used != 61 || !r.weekly.reset.Equal(now.Add(48*time.Hour)) || r.families["opus"].used != 100 || len(r.families) != 1 {
		t.Fatalf("%+v %+v %v", r.five, r.weekly, err)
	}
	for _, bad := range []string{`nope`, `{}`, `{"five_hour":{"utilization":-1},"seven_day":{"utilization":"5"}}`,
		claudeUsage(now, claudeSetup{five: 500, weekly: 500}),
		claudeUsage(now, claudeSetup{fiveReset: -time.Minute, weeklyReset: 30 * 24 * time.Hour})} {
		if _, err := parseClaudeUsage([]byte(bad), now); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	unix := func(d time.Duration) []string { return []string{strconv.FormatInt(now.Add(d).Unix(), 10)} }
	h := http.Header{
		"anthropic-ratelimit-unified-5h-utilization":   {"0.25"},
		"anthropic-ratelimit-unified-5h-reset":         unix(time.Hour),
		"Anthropic-Ratelimit-Unified-7d-Status":        {"rejected"},
		"Anthropic-Ratelimit-Unified-7d-Reset":         unix(24 * time.Hour),
		"Anthropic-Ratelimit-Unified-7d_oi-Status":     {"rejected"},
		"Anthropic-Ratelimit-Unified-7d_oi-Reset":      unix(24 * time.Hour),
		"Anthropic-Ratelimit-Unified-Overage-Status":   {"rejected"},
		"Anthropic-Ratelimit-Unified-7d_opus-Status":   {"allowed"},
		"Anthropic-Ratelimit-Unified-7d_opus-Reset":    unix(time.Hour),
		"Anthropic-Ratelimit-Unified-7d_opus-Whatever": {"x"},
	}
	got, blocked := parseClaudeHeaders(h, now)
	if got.five == nil || got.five.used != 25 || got.weekly == nil || got.weekly.used != 100 || !got.weekly.rejected || len(blocked) != 1 {
		t.Fatalf("%+v %+v %+v", got.five, got.weekly, blocked)
	}
	for _, bad := range []struct{ used, reset string }{
		{"NaN", ""}, {"+Inf", ""}, {"-0.1", ""}, {"25", ""}, {"abc", ""},
		{"0.5", "soon"}, {"0.5", "0"}, {"0.5", strconv.FormatInt(now.Add(6*time.Hour).Unix(), 10)}, {"0.5", "99999999999999999"},
	} {
		reset := bad.reset
		if reset == "" {
			reset = unix(time.Hour)[0]
		}
		got, _ := parseClaudeHeaders(http.Header{"Anthropic-Ratelimit-Unified-5h-Utilization": {bad.used}, "Anthropic-Ratelimit-Unified-5h-Reset": {reset}}, now)
		if got.five != nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestClaudePickOrderAndFallbacks(t *testing.T) {
	f := newClaudeFixture(t)
	all := claudeRequest("a", "b", "c")
	// Nothing read yet: CPA decides.
	f.want("", claudeReasonUnknown, all)
	f.refresh()
	f.want("b", claudeReasonWeekly, all)
	if d := f.e.observations.snapshot().Decisions[0]; d.Provider != "claude" || d.Decision.Comparison.Basis != claudeReasonWeekly ||
		d.Decision.Comparison.Selected.ID != "b" || d.Decision.Comparison.Alternative.ID != "c" || *d.Decision.Comparison.Selected.WeeklyLeft != 80 || d.Decision.Comparison.Selected.Reset == nil {
		t.Fatalf("decision: %+v", d)
	}
	// Only one offered.
	f.want("a", claudeReasonOnly, claudeRequest("a"))
	// A caller pin is CPA's business.
	pinned := claudeRequest("a", "b", "c")
	pinned.Options.Metadata = map[string]any{"pinned_auth_id": "a"}
	f.want("", claudeReasonPin, pinned)
	// The first is used up: move on to the next weekly reset.
	f.usage("b", map[string]claudeLimit{"5h": {1, 2 * time.Hour, "rejected"}, "7d": {0.3, 24 * time.Hour, "allowed"}})
	f.want("c", claudeReasonWeekly, all)
	f.usage("c", map[string]claudeLimit{"5h": {0.1, 2 * time.Hour, ""}, "7d": {1, 3 * 24 * time.Hour, ""}})
	f.want("a", claudeReasonOnly, all)
	f.want("a", claudeReasonOnly, claudeRequest("a", "new"))
	if got := f.e.observations.snapshot().Decisions[0].Decision.Comparison.Basis; got != claudeReasonWeekly {
		t.Fatal("basis", got)
	}
	// No usable login, one unknown: exclude only what is known to be used up.
	response, d := f.pick(claudeRequest("b", "c", "new"))
	if response.Handled || d.Reason != claudeReasonUnknown || !slices.Equal(response.ExcludeCandidates, []string{"b", "c"}) {
		t.Fatalf("unknown: %+v %+v", response, d)
	}
	// Everything used up: CPA decides with every login.
	f.usage("a", map[string]claudeLimit{"5h": {1, 2 * time.Hour, ""}, "7d": {0.5, 5 * 24 * time.Hour, ""}})
	response, d = f.pick(all)
	if response.Handled || response.Reject || len(response.ExcludeCandidates) != 0 || d.Reason != claudeReasonExhausted {
		t.Fatalf("exhausted: %+v %+v", response, d)
	}
}

func TestClaudeLeavesOtherRequestsAlone(t *testing.T) {
	f := newClaudeFixture(t)
	f.refresh()
	f.usage("b", map[string]claudeLimit{"5h": {1, 2 * time.Hour, "rejected"}})
	mixed := claudeRequest("a", "b")
	mixed.Provider, mixed.Providers = "", []string{"claude", "codex"}
	mixed.Candidates = append(mixed.Candidates, pluginapi.SchedulerAuthCandidate{ID: "x", Provider: "codex"})
	response := f.e.pick(mixed)
	if response.Handled || response.Reject || len(response.ExcludeCandidates) != 0 || f.e.observations.snapshot().Decisions[0].Provider != "" {
		t.Fatalf("mixed: %+v", response)
	}
	if len(f.e.states) != 0 {
		t.Fatal("Claude rows reached Codex state")
	}
	// A failed Claude pool hands picks back to CPA and leaves Codex working.
	clock := f.e.claude.now
	f.e.claude.now = func() time.Time { f.e.claude.now = clock; panic("private panic detail") }
	response = f.e.pick(claudeRequest("a", "b"))
	if response.Handled || response.Reject || len(response.ExcludeCandidates) != 0 || !f.e.claude.failed.Load() || f.e.failed.Load() {
		t.Fatalf("panic: %+v", response)
	}
	f.e.states["x"] = readyState(20, 10)
	codex := pluginapi.SchedulerPickRequest{Provider: "codex", Model: "gpt-test", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "x", Provider: "codex"}}}
	if got := f.e.pick(codex); got.AuthID != "x" {
		t.Fatalf("Codex stopped routing: %+v", got)
	}
	s := f.e.monitor()
	if s.State == "failed" || s.WorkerFailed || s.State != "degraded" || s.ManualPriority["claude"] != nil {
		t.Fatalf("state %q %+v", s.State, s.ManualPriority)
	}
	worker := s.History.Incidents[0]
	if worker.Provider != "claude" || worker.Kind != "worker" || worker.Account != "" {
		t.Fatalf("incident: %+v", worker)
	}
}

func TestClaudeHeaderMergeOrder(t *testing.T) {
	f := newClaudeFixture(t)
	f.refresh()
	f.later(time.Second)
	f.usage("b", map[string]claudeLimit{"5h": {0.6, 2 * time.Hour, ""}, "7d": {0.4, 24 * time.Hour, ""}})
	// An earlier reply finishing late cannot lower usage.
	f.usage("b", map[string]claudeLimit{"5h": {0.2, 2 * time.Hour, ""}, "7d": {0.3, 24 * time.Hour, ""}})
	if five, week := f.used("b"); five != 60 || week != 40 {
		t.Fatal("out of order", five, week)
	}
	// Nor can a reply about an earlier window.
	f.usage("b", map[string]claudeLimit{"5h": {0.99, time.Hour, ""}})
	if five, _ := f.used("b"); five != 60 {
		t.Fatal("older window", five)
	}
	// A later reset wins even with less usage.
	f.usage("b", map[string]claudeLimit{"5h": {0.05, 4 * time.Hour, ""}})
	if five, _ := f.used("b"); five != 5 {
		t.Fatal("newer window", five)
	}
	// A header lands while a poll is in flight: the poll may not lower it.
	f.later(time.Minute)
	f.body("b", claudeSetup{five: 1, weekly: 2, fiveReset: f.now.Add(4*time.Hour).Sub(f.now) - time.Minute - time.Second, weeklyReset: 24*time.Hour - time.Minute - time.Second})
	f.fetch.before = func() {
		f.now = f.now.Add(time.Second)
		f.usage("b", map[string]claudeLimit{"5h": {0.8, 4*time.Hour - time.Minute - 2*time.Second, ""}, "7d": {0.5, 24*time.Hour - time.Minute - 2*time.Second, ""}})
	}
	f.e.claude.poll(context.Background(), "b")
	if five, week := f.used("b"); five != 80 || week != 50 {
		t.Fatal("poll racing a header", five, week)
	}
	// A poll that started after the last header may.
	f.later(time.Minute)
	f.body("b", claudeSetup{five: 1, weekly: 2, fiveReset: 4*time.Hour - 2*time.Minute - 2*time.Second, weeklyReset: 24*time.Hour - 2*time.Minute - 2*time.Second})
	f.refresh()
	if five, week := f.used("b"); five != 1 || week != 2 {
		t.Fatal("later poll", five, week)
	}
}

func TestClaudeResetAndAge(t *testing.T) {
	f := newClaudeFixture(t)
	f.body("b", claudeSetup{five: 100, weekly: 20, fiveReset: 30 * time.Second, weeklyReset: 24 * time.Hour})
	f.refresh()
	f.want("c", claudeReasonWeekly, claudeRequest("a", "b", "c"))
	// The next poll of b comes just after its reset.
	if got := f.row("b").NextRefresh; !got.Equal(testNow.Add(35 * time.Second)) {
		t.Fatal("reset poll", got.Sub(testNow))
	}
	f.now = testNow.Add(31 * time.Second)
	if got := f.row("b").Availability; got != "reset_pending_refresh" {
		t.Fatal(got)
	}
	f.body("b", claudeSetup{five: 0, weekly: 20, weeklyReset: 24 * time.Hour})
	f.now = testNow.Add(36 * time.Second)
	f.refresh()
	if row := f.row("b"); row.Availability != "ready" || !row.FiveHourIdle {
		t.Fatalf("after reset: %+v", row)
	}
	f.want("b", claudeReasonWeekly, claudeRequest("a", "b", "c"))
	page := f.e.archive.page(f.now, 0)
	if page.Summary.Resets != 1 {
		t.Fatal("reset event", page.Summary)
	}
	// Usable readings count for 15 minutes; used-up ones until their reset.
	f.usage("a", map[string]claudeLimit{"5h": {1, 2 * time.Hour, ""}})
	f.now = f.now.Add(16 * time.Minute)
	if s := f.e.monitor(); s.State != "degraded" || s.TotalAccounts != 3 || s.WorkerFailed {
		t.Fatal("stale Claude state", s.State, s.TotalAccounts)
	}
	if a, b := f.row("a").Availability, f.row("b").Availability; a != "exhausted" || b != "stale" {
		t.Fatal(a, b)
	}
}

func TestClaudeModelRejection(t *testing.T) {
	f := newClaudeFixture(t)
	f.body("a", claudeSetup{five: 10, weekly: 20, fiveReset: time.Hour, weeklyReset: 5 * 24 * time.Hour,
		extra: `,"seven_day_opus":{"utilization":100,"resets_at":"` + testNow.Add(24*time.Hour).Format(time.RFC3339) + `"}`})
	f.refresh()
	opus := claudeRequest("a", "c")
	opus.Model = "claude-opus-4-6"
	f.want("c", claudeReasonOnly, opus)
	f.want("c", claudeReasonWeekly, claudeRequest("a", "c"))
	// A rejected extra weekly window blocks the requested model only.
	f.usage("b", map[string]claudeLimit{"5h": {0.1, time.Hour, "allowed"}, "7d": {0.2, 24 * time.Hour, "allowed"}, "7d_oi": {1, 24 * time.Hour, "rejected"}})
	f.want("c", claudeReasonWeekly, claudeRequest("b", "c", "a"))
	haiku := claudeRequest("b", "c")
	haiku.Model = "claude-haiku-4-5-20251001"
	f.want("b", claudeReasonWeekly, haiku)
	row := f.row("b")
	if row.Availability != "ready" || len(row.Quota.Models["claude-sonnet-4-5-20250929"]) != 1 || len(row.Quota.Models["claude-haiku-4-5-20251001"]) != 0 {
		t.Fatalf("model windows: %+v", row.Quota.Models)
	}
	// Once its reset passes the limit leaves the row and the pick.
	f.now = testNow.Add(25 * time.Hour)
	f.usage("b", map[string]claudeLimit{"5h": {0.1, time.Hour, ""}, "7d": {0.2, 24 * time.Hour, ""}})
	if models := f.row("b").Quota.Models; len(models) != 0 {
		t.Fatalf("expired model windows: %+v", models)
	}
	f.want("b", claudeReasonOnly, claudeRequest("b", "c"))
}

func TestClaudeCredentialChanges(t *testing.T) {
	f := newClaudeFixture(t)
	f.refresh()
	calls := len(f.fetch.calls)
	// A new token for the same account keeps the reading.
	f.host.write("b", func(c *claudeCredential) { c.AccessToken = "rotated" })
	f.refresh()
	f.want("b", claudeReasonWeekly, claudeRequest("a", "b", "c"))
	if len(f.fetch.calls) != calls {
		t.Fatal("token refresh should not force a poll")
	}
	// Another account behind the same file discards it.
	sent := f.now
	f.now = f.now.Add(time.Minute)
	f.fetch.err = errors.New("offline")
	f.host.write("b", func(c *claudeCredential) { c.AccountUUID = "uuid-other" })
	f.refresh()
	if row := f.row("b"); row.Quota != nil || row.Availability != "unknown" {
		t.Fatalf("kept a replaced login's reading: %+v", row.Quota)
	}
	if state := f.e.monitor().State; state != "degraded" {
		t.Fatal("state with an unread login", state)
	}
	// A reply to a request sent to the old login is ignored.
	f.e.claude.handleUsage(pluginapi.UsageRecord{Provider: "claude", AuthID: "b", AuthIndex: "i-b", RequestedAt: sent,
		ResponseHeaders: f.headers(map[string]claudeLimit{"5h": {0.1, time.Hour, ""}, "7d": {0.1, time.Hour, ""}})})
	f.e.claude.handleUsage(pluginapi.UsageRecord{Provider: "claude", AuthID: "b", AuthIndex: "other", RequestedAt: f.now,
		ResponseHeaders: f.headers(map[string]claudeLimit{"5h": {0.1, time.Hour, ""}})})
	if f.row("b").Quota != nil {
		t.Fatal("replaced login accepted headers")
	}
	// So is a poll that was in flight when the account changed.
	f.fetch.err = nil
	f.later(time.Minute)
	f.body("uuid", claudeSetup{})
	f.fetch.before = func() {
		f.host.write("c", func(c *claudeCredential) { c.Organization = "other" })
		f.refresh2("c")
	}
	f.e.claude.poll(context.Background(), "c")
	if row := f.row("c"); row.Quota != nil {
		t.Fatalf("in-flight poll applied to a replaced login: %+v", row.Quota)
	}
}

// refresh2 adopts one rewritten file the way the roster pass does.
func (f *claudeFixture) refresh2(id string) {
	cred, err := f.e.claude.readCredential("i-" + id)
	if err != nil {
		f.t.Fatal(err)
	}
	f.e.claude.mu.Lock()
	defer f.e.claude.mu.Unlock()
	f.e.claude.adoptLocked(id, "i-"+id, "new", "", cred, f.now)
}

func TestClaudePollErrors(t *testing.T) {
	f := newClaudeFixture(t)
	f.fetch.err = &quotaError{code: "quota_http_429"}
	for _, want := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour, time.Hour} {
		f.refresh()
		if row := f.row("a"); row.Error != "quota_http_429" || row.NextRefresh.Sub(f.now) != want {
			t.Fatal(row.Error, row.NextRefresh.Sub(f.now), want)
		}
		f.later(time.Hour)
	}
	f.fetch.err = &quotaError{code: "quota_http_429", retryAfter: time.Hour}
	f.e.claude.accounts["a"].failures = 0
	f.refresh()
	if got := f.row("a").NextRefresh.Sub(f.now); got != time.Hour {
		t.Fatal("retry after", got)
	}
	if f.e.monitor().State != "degraded" {
		t.Fatal(f.e.monitor().State)
	}
	// A rewritten file does not cut a rate-limit wait short.
	f.host.write("a", func(c *claudeCredential) { c.AccessToken = "rotated" })
	f.refresh()
	if got := f.row("a").NextRefresh.Sub(f.now); got != time.Hour {
		t.Fatal("token refresh cut the wait", got)
	}
	f.fetch.err = nil
	f.later(time.Hour)
	f.body("a", claudeSetup{five: 10, weekly: 20, fiveReset: time.Hour, weeklyReset: 24 * time.Hour})
	f.refresh()
	if row := f.row("a"); row.Error != "" || row.Availability != "ready" {
		t.Fatalf("%+v", row)
	}
	if got := f.e.monitor().History.Incidents[0]; got.Provider != "claude" || got.Code != "recovered" {
		t.Fatalf("%+v", got)
	}
	// An unreadable file leaves the login unknown, and it comes back.
	f.host.getErr = errors.New("private detail")
	f.host.write("a", func(*claudeCredential) {})
	f.refresh()
	if row := f.row("a"); row.Error != "credential_read_failed" || row.Quota != nil {
		t.Fatalf("%+v", row)
	}
	f.host.getErr = nil
	f.refresh()
	if row := f.row("a"); row.Error != "" || row.Quota == nil {
		t.Fatalf("%+v", row)
	}
}

func TestClaudeMonitorAndHistory(t *testing.T) {
	f := newClaudeFixture(t)
	f.e.states["x"] = readyState(20, 10)
	f.refresh()
	req := claudeRequest("a", "b", "c")
	f.want("b", claudeReasonWeekly, req)
	s := f.e.monitor()
	if s.TotalAccounts != 4 || s.FreshAccounts != 4 || s.State != "healthy" || len(s.Accounts) != 4 {
		t.Fatalf("totals: %d %d %q", s.TotalAccounts, s.FreshAccounts, s.State)
	}
	raw, _ := json.Marshal(f.row("b"))
	for _, forbidden := range []string{`"smart"`, `"warmup`, `"reset_credits`, `"free_plan`, "token-", "uuid-", "org-"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatal(forbidden, string(raw))
		}
	}
	for _, needed := range []string{`"provider":"claude"`, `"plan_type":"max"`, `"email":"b@example.test"`, `"auth_index":"i-b"`, `"availability":"ready"`} {
		if !strings.Contains(string(raw), needed) {
			t.Fatal(needed, string(raw))
		}
	}
	f.e.claude.handleUsage(pluginapi.UsageRecord{Provider: "claude", AuthID: "b", AuthIndex: "i-b", RequestID: "r1", Model: req.Model, Generate: true, RequestedAt: f.now})
	f.e.claude.handleUsage(pluginapi.UsageRecord{Provider: "claude", AuthID: "b", AuthIndex: "i-b", RequestID: "r1", Model: req.Model, Generate: true, RequestedAt: f.now})
	page := f.e.archive.page(f.now, 0)
	f.e.claude.accountNames(page.Accounts)
	if len(page.Events) != 2 || page.Summary.Picks != 1 || page.Summary.Completed != 1 {
		t.Fatalf("history: %+v", page.Summary)
	}
	for _, event := range page.Events {
		if event.Provider != "claude" || event.Model != req.Model || page.Accounts[event.Account] != "b" {
			t.Fatalf("event: %+v %v", event, page.Accounts)
		}
	}
	// Refreshing only headers are readings, never executions.
	f.e.claude.handleUsage(pluginapi.UsageRecord{Provider: "claude", AuthID: "b", AuthIndex: "i-b", RequestedAt: f.now, Failed: true,
		ResponseHeaders: f.headers(map[string]claudeLimit{"5h": {1, 2 * time.Hour, "rejected"}})})
	if got := f.row("b").Availability; got != "exhausted" || len(f.e.archive.page(f.now, 0).Events) != 2 {
		t.Fatal("count-token or verify reply", got)
	}
}

func TestClaudeExecutionTokenAccounting(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		detail                pluginapi.UsageDetail
		input, cached, output int64
	}{
		{"all categories", pluginapi.UsageDetail{InputTokens: 10, CacheReadTokens: 20, CacheCreationTokens: 30, CachedTokens: 20, OutputTokens: 7}, 60, 20, 7},
		{"write fallback is not a read", pluginapi.UsageDetail{InputTokens: 10, CacheCreationTokens: 30, CachedTokens: 30}, 40, 0, 0},
		{"negative values", pluginapi.UsageDetail{InputTokens: -10, CacheReadTokens: -20, CacheCreationTokens: 30, OutputTokens: -1}, 30, 0, 0},
		{"overflow", pluginapi.UsageDetail{InputTokens: 1<<63 - 1, CacheReadTokens: 1, CacheCreationTokens: 2}, 1<<63 - 1, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newClaudeFixture(t)
			f.e.claude.handleUsage(pluginapi.UsageRecord{Provider: "claude", AuthID: "a", Generate: true, Detail: tc.detail})
			events := f.e.archive.page(f.now, 0).Events
			if len(events) != 1 || events[0].Input != tc.input || events[0].Cached != tc.cached || events[0].Output != tc.output {
				t.Fatalf("execution: %+v", events)
			}
		})
	}
}

func TestClaudeLogs(t *testing.T) {
	f := newClaudeFixture(t)
	p := &pluginRuntime{host: f.host}
	p.active.Store(f.e)
	f.refresh()
	req := claudeRequest("a", "b", "c")
	req.Options.Metadata = map[string]any{"trace_id": "0f1e2d3c", "prompt": "private prompt"}
	raw, _ := json.Marshal(req)
	p.handle("scheduler.pick", raw)
	record, _ := json.Marshal(pluginapi.UsageRecord{Provider: "claude", AuthID: "b", AuthIndex: "i-b", TraceID: "0f1e2d3c", Model: req.Model, Failed: true,
		Failure: pluginapi.UsageFailure{StatusCode: 429, Body: "private body"}, RequestedAt: f.now,
		ResponseHeaders: f.headers(map[string]claudeLimit{"5h": {1, 2 * time.Hour, "rejected"}})})
	p.handle("usage.handle", record)
	if len(f.host.logs) != 2 || !strings.Contains(f.host.logs[0]["message"], "claude pick {") || !strings.Contains(f.host.logs[1]["message"], "claude usage {") {
		t.Fatal(f.host.logs)
	}
	for _, line := range f.host.logs {
		for _, private := range []string{"private", "secret", "token-", `"b"`, "example.test"} {
			if strings.Contains(line["message"], private) {
				t.Fatal("log leaked", private, line)
			}
		}
	}
	if f.row("b").Availability != "exhausted" {
		t.Fatal("usage.handle did not apply headers")
	}
}

func claudePriorityFixture(t *testing.T) *claudeFixture {
	t.Helper()
	f := newClaudeFixture(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f.e.claude.cfg.WarmupDirectory = dir
	f.e.claude.openPriority()
	t.Cleanup(f.e.claude.closePriority)
	f.refresh()
	return f
}

func (f *claudeFixture) post(provider, action, id string) (int, string) {
	f.t.Helper()
	body := map[string]string{"action": action}
	if provider != "" {
		body["provider"] = provider
	}
	view := f.e.monitor().ManualPriority["claude"]
	body["revision"] = view.Revision
	if id != "" {
		row := f.row(id)
		body["auth_index"], body["priority_key"] = row.Index, row.PriorityKey
	}
	raw, _ := json.Marshal(body)
	p := &pluginRuntime{host: f.host}
	p.active.Store(f.e)
	r := p.management(pluginapi.ManagementRequest{Method: "POST", Path: manualPriorityPath, Headers: http.Header{"Content-Type": {"application/json"}}, Body: raw})
	var reply struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.Body, &reply)
	return r.StatusCode, reply.Code
}

func (f *claudeFixture) choose(id string) {
	f.t.Helper()
	if status, code := f.post("claude", "set", id); status != 200 {
		f.t.Fatal(status, code)
	}
}

func (f *claudeFixture) chosen() string {
	return f.e.monitor().ManualPriority["claude"].Index
}

func TestClaudeManualPriority(t *testing.T) {
	requirePrivateState(t)
	f := claudePriorityFixture(t)
	all := claudeRequest("a", "b", "c")
	if status, _ := f.post("", "set", "a"); status != 400 {
		t.Fatal("provider is required", status)
	}
	if status, _ := f.post("gemini", "set", "a"); status != 400 {
		t.Fatal("unknown provider", status)
	}
	// The Codex choice is a different one and is unavailable here.
	if status, _ := f.post("codex", "clear", ""); status == 200 {
		t.Fatal("codex clear", status)
	}
	// Nothing Claude does touches a Codex choice.
	codex := priorityChoice{ID: "x", Index: "i-x", Member: warmupMemberKey("space", "x"), Since: testNow, Until: testNow.Add(time.Hour)}
	f.e.manual.revision, f.e.manual.choice = "codex-revision", codex
	f.choose("a")
	view := f.e.monitor().ManualPriority
	if view["codex"].Index != "i-x" || view["codex"].Revision != "codex-revision" || view["claude"].Index != "i-a" || view["claude"].Until == nil || view["claude"].Paused {
		t.Fatalf("%+v %+v", view["codex"], view["claude"])
	}
	if status, _ := f.post("claude", "clear", ""); status != 200 || f.e.manual.choice != codex || f.chosen() != "" {
		t.Fatal("independent clear", status)
	}
	f.choose("a")
	f.want("a", claudeReasonManual, all)
	// Not offered: fall back without ending the choice.
	f.want("b", claudeReasonWeekly, claudeRequest("b", "c"))
	f.want("a", claudeReasonManual, all)
	// It survives a restart.
	f.e.claude.closePriority()
	f.e.claude.openPriority()
	if f.chosen() != "i-a" {
		t.Fatal("not restored")
	}
	// It ends at the 5h reset.
	f.now = testNow.Add(2 * time.Hour)
	f.e.claude.reconcilePriority(nil)
	if f.chosen() != "" || f.e.claude.priority.choice.ID != "" {
		t.Fatal("did not expire")
	}
	f.later(0)
	f.body("a", claudeSetup{five: 10, weekly: 20, fiveReset: 5 * time.Hour, weeklyReset: 5 * 24 * time.Hour})
	f.body("b", claudeSetup{five: 10, weekly: 20, fiveReset: time.Hour, weeklyReset: 24 * time.Hour})
	f.refresh()
	for name, end := range map[string]func(){
		"five used up":   func() { f.usage("a", map[string]claudeLimit{"5h": {1, 5 * time.Hour, ""}}) },
		"weekly used up": func() { f.usage("a", map[string]claudeLimit{"7d": {1, 5 * 24 * time.Hour, "rejected"}}) },
		"replaced": func() {
			f.host.write("a", func(c *claudeCredential) { c.AccountUUID = "uuid-new" })
			f.fetch.bodies["uuid-new"] = f.fetch.bodies["uuid-a"]
			f.refresh()
		},
		"disabled": func() { f.host.entries[0].Disabled = true; f.refresh() },
		"removed":  func() { f.host.entries = f.host.entries[1:]; f.refresh() },
	} {
		f.host.entries[0].Disabled = false
		if f.host.entries[0].ID != "a" {
			f.host.entries = append([]pluginapi.HostAuthFileEntry{{ID: "a", AuthIndex: "i-a", Provider: "claude", ModTime: testNow}}, f.host.entries...)
		}
		// Start each case from a clean reading.
		f.e.claude.accounts = map[string]*claudeAccount{}
		f.refresh()
		f.choose("a")
		end()
		if f.chosen() != "" {
			t.Fatal("choice survived:", name)
		}
	}
	// A stale card or a changed file is refused.
	f.e.claude.accounts = map[string]*claudeAccount{}
	f.refresh()
	row := f.row("b")
	f.host.write("b", func(c *claudeCredential) { c.AccountUUID = "swapped" })
	raw, _ := json.Marshal(priorityAction{Provider: "claude", Action: "set", Revision: f.e.claude.priority.revision, Index: row.Index, Key: row.PriorityKey})
	var action priorityAction
	_ = json.Unmarshal(raw, &action)
	if status, code := f.e.claude.changePriority(action); status != 409 || code != "not_eligible" {
		t.Fatal(status, code)
	}
	action.Revision = "old"
	if status, code := f.e.claude.changePriority(action); status != 409 || code != "stale_priority" {
		t.Fatal(status, code)
	}
}

func TestClaudeManualPriorityIdleTimer(t *testing.T) {
	requirePrivateState(t)
	f := claudePriorityFixture(t)
	f.later(time.Minute)
	f.body("a", claudeSetup{weekly: 20, weeklyReset: 5 * 24 * time.Hour})
	f.refresh()
	f.choose("a")
	if view := f.e.monitor().ManualPriority["claude"]; view.Until != nil || view.Index != "i-a" {
		t.Fatalf("%+v", view)
	}
	f.want("a", claudeReasonManual, claudeRequest("a", "b"))
	// The first timer to start ends the choice later.
	f.now = f.now.Add(time.Minute)
	f.usage("a", map[string]claudeLimit{"5h": {0.01, 5 * time.Hour, ""}})
	end := f.now.Add(5 * time.Hour)
	if view := f.e.monitor().ManualPriority["claude"]; view.Until == nil || !view.Until.Equal(end) {
		t.Fatalf("not bound: %+v", view)
	}
	f.later(time.Minute)
	f.body("a", claudeSetup{weekly: 20, weeklyReset: 5*24*time.Hour - 3*time.Minute})
	f.refresh()
	if f.chosen() != "" {
		t.Fatal("choice outlived its window")
	}
}

type blockingClaudeFetcher struct{ started, stopped chan struct{} }

func (f *blockingClaudeFetcher) Fetch(ctx context.Context, _ claudeCredential) ([]byte, error) {
	close(f.started)
	<-ctx.Done()
	close(f.stopped)
	return nil, ctx.Err()
}

func TestClaudeWorkerShutdown(t *testing.T) {
	f := newClaudeFixture(t)
	fetch := &blockingClaudeFetcher{make(chan struct{}), make(chan struct{})}
	f.e.claude.fetcher = fetch
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.e.claude.run(ctx) }()
	<-fetch.started
	// Picks do not wait for the request in flight.
	f.want("", claudeReasonUnknown, claudeRequest("a", "b"))
	cancel()
	for _, c := range []chan struct{}{fetch.stopped, done} {
		select {
		case <-c:
		case <-time.After(time.Second):
			t.Fatal("worker did not stop")
		}
	}
	if f.e.claude.failed.Load() {
		t.Fatal("stop is not a failure")
	}
}

func TestClaudeFetchRequest(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		switch r.URL.Path {
		case "/limited":
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
		case "/redirect":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/large":
			_, _ = w.Write(make([]byte, maxUsageBytes+1))
		default:
			_, _ = w.Write([]byte("{}"))
		}
	}))
	defer server.Close()
	client := newHTTPFetcher().client
	cred := claudeCredential{Type: "claude", AccessToken: "token"}
	fetch := func(path string, c claudeCredential) error {
		_, err := (&httpClaudeFetcher{client: client, endpoint: server.URL + path}).Fetch(context.Background(), c)
		return err
	}
	if err := fetch("/ok", cred); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"Authorization": "Bearer token", "Anthropic-Beta": "oauth-2025-04-20", "Accept": "application/json", "User-Agent": "claude-cli/2.1.280 (external, cli)"} {
		if got.Get(name) != want {
			t.Fatal(name, got.Get(name))
		}
	}
	var qerr *quotaError
	if err := fetch("/limited", cred); !errors.As(err, &qerr) || qerr.code != "quota_http_429" || qerr.retryAfter != 2*time.Minute {
		t.Fatal(err)
	}
	if err := fetch("/redirect", cred); err == nil || err.Error() != "quota_http_302" {
		t.Fatal("redirect followed", err)
	}
	if err := fetch("/large", cred); err == nil || err.Error() != "invalid_quota_body" {
		t.Fatal(err)
	}
	custom := cred
	custom.BaseURL = "https://elsewhere.test"
	if err := fetch("/ok", custom); err == nil || err.Error() != "custom_base_url_unsupported" {
		t.Fatal(err)
	}
}

func TestStoredHistoryWithoutProvider(t *testing.T) {
	requirePrivateState(t)
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	old := `{"dropped":0,"events":[{"sequence":1,"at":"` + testNow.Add(-time.Minute).Format(time.RFC3339) + `","kind":"pick","eligible":1,"candidates":[]}]}`
	if err := writePrivateState(root, chunkName(0), []byte(old)); err != nil {
		t.Fatal(err)
	}
	var a routingArchive
	a.open(root, testNow)
	page := a.page(testNow, 0)
	if page.StorageError || page.Summary.Picks != 1 || page.Events[0].Provider != "" || eventProvider(page.Events[0]) != "codex" {
		t.Fatalf("stored event: %+v", page)
	}
	a.add(routeEvent{Kind: "no_pick", At: testNow})
	if a.page(testNow, 0).Events[0].Provider != "codex" {
		t.Fatal("new events name their provider")
	}
	for model, want := range map[string]string{"gpt-6.3-astra": "gpt-6.3-astra", "gpt-6-chat-thinking": "gpt-6-chat-thinking", "claude-sonnet-4-5-20250929": "claude-sonnet-4-5-20250929",
		"claude-fable-5-2": "claude-fable-5-2", "claude-3-7-sonnet-20250219": "claude-3-7-sonnet-20250219", "claude-opus-private": "other", "my-alias": "other", "claude-sonnet-4-secret": "other"} {
		if got := historyModel(model); got != want {
			t.Fatal(model, got)
		}
	}
}
