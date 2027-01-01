package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestHistoryEarlyRefillContextAndPersistence(t *testing.T) {
	requirePrivateState(t)
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	e := &engine{states: map[string]accountState{}}
	e.archive.open(root, now.Add(-time.Hour))
	state := func(id, index, member string) accountState {
		s := accountState{Index: index, Snapshot: &quotaSnapshot{warmupAccountKey: warmupMemberKey("workspace-secret", member)}}
		e.states[id] = s
		return s
	}
	a := state("private-a", "a", "member-a")
	alias := state("private-alias", "alias", "member-a")
	b := state("private-b", "b", "member-b")
	c := state("private-c", "c", "member-c")
	e.recordEarlyRefillLocked(&b, "five_hour", 50, 10, now.Add(-10*time.Minute))
	e.recordEarlyRefillLocked(&b, "five_hour", 40, 5, now.Add(-time.Minute))
	e.recordEarlyRefillLocked(&c, "five_hour", 40, 5, now.Add(-10*time.Minute-time.Nanosecond))
	e.recordEarlyRefillLocked(&c, "weekly", 40, 5, now.Add(-time.Minute))
	e.recordEarlyRefillLocked(&alias, "five_hour", 30, 1, now.Add(-time.Minute))
	e.recordEarlyRefillLocked(&a, "five_hour", 0, 0, now)
	e.archive.add(routeEvent{Kind: "reset", At: now, Account: accountRef("private-a", a), ResetAt: &now})
	e.archive.flush(now)
	loaded := routingArchive{}
	loaded.open(root, now.Add(time.Second))
	if loaded.storageError {
		t.Fatal("history load failed")
	}
	page := loaded.page(now.Add(time.Second), 0)
	if len(page.Events) != 7 || page.Summary.Resets != 1 || page.Summary.EarlyRefills != 6 || page.ByAccount[accountRef("private-a", a)].EarlyRefills != 1 {
		t.Fatalf("events/summary: %+v", page)
	}
	x := page.Events[1]
	if x.Kind != "early_refill" || x.Account != accountRef("private-a", a) || x.RelatedMembers == nil || *x.RelatedMembers != 1 || x.BeforeUsed == nil || *x.BeforeUsed != 0 || x.AfterUsed == nil || *x.AfterUsed != 0 {
		t.Fatalf("event: %+v", x)
	}
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"before_used":0`, `"after_used":0`, `"related_members":1`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %s: %s", want, raw)
		}
	}
	for _, secret := range []string{"private-a", "member-a", "workspace-secret", "member_ref"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("leaked %s", secret)
		}
	}
	reset, _ := json.Marshal(page.Events[0])
	for _, field := range []string{"before_used", "after_used", "related_members", "member_ref"} {
		if strings.Contains(string(reset), field) {
			t.Fatalf("reset changed: %s", reset)
		}
	}
	// The management endpoint must expose the same safe event, not member_ref.
	endpointEngine := &engine{states: e.states, now: func() time.Time { return now.Add(time.Second) }}
	endpointEngine.archive.open(root, now.Add(time.Second))
	p := &pluginRuntime{}
	p.active.Store(endpointEngine)
	response := p.historyManagement(pluginapi.ManagementRequest{}, http.Header{})
	if response.StatusCode != http.StatusOK || strings.Contains(string(response.Body), "member_ref") || !strings.Contains(string(response.Body), `"before_used":0`) {
		t.Fatalf("endpoint status %d: %s", response.StatusCode, response.Body)
	}
	// Loaded private evidence also supplies context after restart.
	e2 := &engine{states: e.states}
	e2.archive.open(root, now.Add(time.Second))
	e2.recordEarlyRefillLocked(&c, "five_hour", 20, 0, now.Add(time.Second))
	got := e2.archive.page(now.Add(time.Second), 0).Events[0]
	if got.RelatedMembers == nil || *got.RelatedMembers != 2 {
		t.Fatalf("reloaded context: %+v", got)
	}
}
