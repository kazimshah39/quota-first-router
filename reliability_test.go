package main

import (
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func pairedRoutes() (*engine, pluginapi.SchedulerPickRequest) {
	e := smartEngine()
	r := fixtureRequest()
	r.Candidates = r.Candidates[:2]
	for _, id := range []string{"a", "b"} {
		sample(e, id, 0, 20, 10, &hostActivity{Epoch: "epoch"})
	}
	return e, r
}

func TestPerModelStability(t *testing.T) {
	e, r := pairedRoutes()
	now := testNow
	e.now = func() time.Time { return now }
	set := func(id string, minutes int) {
		s := e.states[id]
		end := now.Add(time.Duration(minutes) * time.Minute)
		s.Snapshot.FiveHour.ResetsAt = &end
		s.Snapshot.recoveryFive.End = end.Unix()
	}
	set("a", 21)
	set("b", 20)
	onlyA := r
	onlyA.Candidates = r.Candidates[:1]
	if e.pick(onlyA).AuthID != "a" {
		t.Fatal("initial choice")
	}
	other := r
	other.Model = "gpt-other"
	if e.pick(other).AuthID != "b" {
		t.Fatal("cross-model preference")
	}
	if e.pick(r).AuthID != "a" || e.last.Reason != "smart_stable" {
		t.Fatalf("lost per-model choice: %+v", e.last)
	}
	// Near-equal reset order alternates as successive readings jitter. The
	// reset-only baseline flips every time. The stable router should not.
	for i := range 30 {
		set("a", 19+2*(i%2))
		if e.pick(r).AuthID != "a" {
			t.Fatal("flipped within band", i)
		}
	}
	if got := e.archive.page(now, 0).Summary.Switches; got != 0 {
		t.Fatal(got)
	}
	t.Log("30 alternating close deadlines: 29 reset-first switches, 0 same-model switches")
	set("a", 6)
	set("b", 5)
	if e.pick(r).AuthID != "b" {
		t.Fatal("stability hid imminent reset")
	}
	set("a", 20)
	set("b", 21)
	now = now.Add(2 * time.Minute)
	if e.pick(r).AuthID != "b" {
		t.Fatal("preference expired too early")
	}
	if e.pick(onlyA).AuthID != "a" {
		t.Fatal("could not establish recent choice for capacity test")
	}
	// The quota reading is exactly two minutes old, but remains eligible
	// until MaxAge. Its matching host activity must still beat stability.
	s := e.states["a"]
	s.learning.activity.Active = 90
	e.states["a"] = s
	if e.pick(r).AuthID != "b" || e.last.Reason != "smart_capacity" {
		t.Fatal("capacity lost")
	}
	if x := e.archive.page(now, 0).Events[0]; x.Cause != "capacity" || x.From == "" {
		t.Fatal(x)
	}
}

func TestModelOverloadAndFailover(t *testing.T) {
	for _, status := range []int{502, 503, 504, 400, 429} {
		e, r := pairedRoutes()
		now := testNow
		e.now = func() time.Time { return now }
		const trace = "a8123456"
		r.Options.Metadata = map[string]any{pluginapi.SelectionIDMetadataKey: "pick", "trace_id": trace}
		if e.pick(r).AuthID != "a" {
			t.Fatal("unexpected first choice")
		}
		rec := pluginapi.UsageRecord{RequestID: "execution", TraceID: trace, SelectionID: "pick", AuthID: "a", AuthIndex: "a", Model: r.Model, Failed: true, Failure: pluginapi.UsageFailure{StatusCode: status}}
		e.accountUsage(rec)
		e.accountUsage(rec)
		r.Options.Metadata = nil
		if status < 500 {
			if e.pick(r).AuthID != "a" {
				t.Fatal("not overload", status)
			}
			continue
		}
		if e.pick(r).AuthID != "b" || e.last.Reason != "smart_overload" {
			t.Fatalf("no alternate: %+v", e.last)
		}
		rec.RequestID = "retry"
		rec.SelectionID = ""
		rec.AuthID = "b"
		rec.AuthIndex = "b"
		rec.Failed = false
		rec.Detail.InputTokens = 200
		rec.Detail.CachedTokens = 100
		e.accountUsage(rec)
		h := e.archive.page(now, 0)
		if h.Summary.Failures != 1 || h.Summary.Failovers != 1 || h.Summary.Completed != 1 || h.Summary.Input != 200 || h.Summary.Cached != 100 || h.Events[1].Cause != "overload" {
			t.Fatal(h.Summary)
		}
		other := r
		other.Model = "gpt-another"
		if e.pick(other).AuthID != "a" {
			t.Fatal("cross-model overload")
		}
		only := r
		only.Candidates = r.Candidates[:1]
		if e.pick(only).AuthID != "a" {
			t.Fatal("blocked sole usable account")
		}
		pinned := r
		pinned.Options.Metadata = map[string]any{"pinned_auth_id": "a"}
		if e.pick(pinned).AuthID != "a" {
			t.Fatal("pin blocked")
		}
		r.Candidates[0].Attributes = map[string]string{"qfr_member": e.states["a"].usageKey()}
		if d := choose(r, e.states, now, ranking{preferred: "a", model: r.Model, maxAge: time.Minute, overloads: e.routes.overloads}); d.AuthID != "a" || d.Reason != "manual_priority" {
			t.Fatal(d)
		}
		now = now.Add(time.Minute)
		if e.pick(r).AuthID != "a" {
			t.Fatal("expired overload")
		}
	}
}

func TestKnownEmptyOnly(t *testing.T) {
	e, r := pairedRoutes()
	e.states["a"].Snapshot.PlanType = "free"
	e.states["b"].Snapshot.FiveHour.Utilization = ptrFloat(100)
	if got := e.pick(r); !got.Handled || !got.Reject || got.AuthID != "" {
		t.Fatal(got)
	}
	if x := e.archive.page(testNow, 0).Events[0]; x.Kind != "no_pick" || x.Free != 1 || x.Exhausted != 1 || x.Eligible != 0 {
		t.Fatal(x)
	}
	pinned := r
	pinned.Options.Metadata = map[string]any{"pinned_auth_id": "b"}
	if e.pick(pinned).Reject {
		t.Fatal("rejected caller pin")
	}
	mixed := r
	mixed.Providers = []string{"codex", "other"}
	if e.pick(mixed).Handled {
		t.Fatal("mixed provider")
	}
	delete(e.states, "b")
	if e.pick(r).Handled {
		t.Fatal("unknown must delegate")
	}
}

func TestArchiveResetSamples(t *testing.T) {
	e, _ := pairedRoutes()
	s := e.states["a"]
	prev := s
	q := *s.Snapshot
	prev.Snapshot = &q
	q.recoveryFive = &quotaReading{Used: 81, End: testNow.Unix() + 30}
	q.recoveryWeek = &quotaReading{Used: 100, End: testNow.Unix() + 40}
	now := testNow.Add(time.Minute)
	s.Snapshot.ReadAt = now
	e.recordRollover("a", prev, s, now)
	h := e.archive.page(now, 0)
	if len(h.Events) != 2 || h.Summary.Resets != 2 || *h.Events[1].Left != 19 || *h.Events[0].Left != 0 || h.Events[0].Window != "weekly" || !h.Events[0].SampledAt.Equal(testNow) {
		t.Fatal(h)
	}
	prev.resetConfirmation = &resetConfirmation{}
	e.recordRollover("a", prev, s, now)
	prev.resetConfirmation = nil
	q.recoveryFive.Used = 0
	q.recoveryWeek.End = now.Add(time.Minute).Unix()
	e.recordRollover("a", prev, s, now)
	q.recoveryFive.Used = 13
	q.tokenDigest = "replacement"
	e.recordRollover("a", prev, s, now)
	q.tokenDigest = s.Snapshot.tokenDigest
	s.Snapshot.ReadAt = now.Add(10 * time.Minute)
	e.recordRollover("a", prev, s, s.Snapshot.ReadAt)
	if e.archive.page(now, 0).Summary.Resets != 2 {
		t.Fatal("counted manual, idle, changed or stale window")
	}
}

func TestPrivateArchive(t *testing.T) {
	requirePrivateState(t)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	e, r := pairedRoutes()
	e.archive.open(root, testNow)
	const trace = "4cb183a0-7fa1-4545-bfa2-123456789abc"
	r.Options.Metadata = map[string]any{"trace_id": trace, "prompt": "private-prompt"}
	r.Model = "private@example.com"
	for range chunkSize + 3 {
		e.pick(r)
	}
	e.archive.flush(testNow)
	b, err := root.ReadFile(chunkName(0))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{trace, "private-prompt", r.Model, e.states["a"].usageKey(), `"account":"a"`} {
		if strings.Contains(string(b), secret) {
			t.Fatal("secret persisted", secret)
		}
	}
	reloaded, _ := pairedRoutes()
	reloaded.archive.open(root, testNow)
	a := reloaded.archive.page(testNow, 0)
	if !a.Persistent || a.StorageError || a.Summary.Picks != chunkSize+3 || len(a.Events) != pageSize || a.NextBefore != a.Events[pageSize-1].Sequence {
		t.Fatal(a.Summary)
	}
	next := reloaded.archive.page(testNow, a.NextBefore)
	if next.Events[0].Sequence != a.NextBefore-1 || next.Events[0].Account != accountRef("a", reloaded.states["a"]) {
		t.Fatal("pagination")
	}
	p := pluginRuntime{}
	p.active.Store(reloaded)
	req := pluginapi.ManagementRequest{Method: "GET", Path: historyPath, Query: url.Values{"before": {"bad"}}}
	if p.management(req).StatusCode != 400 {
		t.Fatal("bad cursor")
	}
	req.Query = nil
	resp := p.management(req)
	var page historyPage
	if resp.StatusCode != 200 || json.Unmarshal(resp.Body, &page) != nil || page.Accounts[page.Events[0].Account] != "a" {
		t.Fatal("history endpoint")
	}
	reloaded.archive.flush(testNow.Add(archiveTTL))
	if _, err = root.Stat(chunkName(0)); !os.IsNotExist(err) || reloaded.archive.page(testNow.Add(archiveTTL), 0).Summary.Picks != 0 {
		t.Fatal("history not expired")
	}
	var memory routingArchive
	for range memoryChunks*chunkSize + 2 {
		memory.add(routeEvent{Kind: "pick", At: testNow})
	}
	if h := memory.page(testNow, 0); h.Persistent || h.Dropped != 2 || h.Summary.Picks != memoryChunks*chunkSize {
		t.Fatal("memory cap")
	}
}
