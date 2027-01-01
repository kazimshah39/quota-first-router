package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestHistoryEvidenceIdentityPrivacy(t *testing.T) {
	id := "person@example.com"
	q := &quotaSnapshot{warmupAccountKey: warmupMemberKey("space", "member")}
	states := map[string]accountState{id: {Snapshot: q}, "absent": {Snapshot: &quotaSnapshot{warmupAccountKey: warmupMemberKey("space", "other")}}}
	req := pluginapi.SchedulerPickRequest{Candidates: []pluginapi.SchedulerAuthCandidate{{ID: id, Attributes: map[string]string{"qfr_member": q.warmupAccountKey}}}}
	d := decision{Candidates: []candidateNote{{ID: id, Reason: "ready"}}}
	candidates, partial := historyCandidates(req, d, states)
	if partial || len(candidates) != 2 || candidates[1].Reason != "ready" || candidates[0].Reason != "not_offered" {
		t.Fatalf("unexpected evidence: %#v %v", candidates, partial)
	}
	b, _ := json.Marshal(routeEvent{Candidates: candidates})
	if strings.Contains(string(b), id) || strings.Contains(string(b), q.warmupAccountKey) || strings.Contains(string(b), "monitored_refs") {
		t.Fatal("private identity leaked")
	}
	req.Candidates[0].Attributes["qfr_member"] = "replaced"
	c, partial := historyCandidates(req, d, states)
	if !partial || c[1].Reason != "unknown" {
		t.Fatal("replacement was attributed")
	}
	req.Candidates[0].Attributes = nil
	c, partial = historyCandidates(req, d, states)
	if !partial || c[1].Reason != "unknown" {
		t.Fatal("unproven identity was attributed")
	}
	req.Options.Metadata = map[string]any{"pinned_auth_id": id}
	c, _ = historyCandidates(req, d, states)
	if c[0].Reason != "pinned_elsewhere" {
		t.Fatal(c)
	}
	for _, reason := range []string{"ready", "exhausted", "free_plan_excluded", "disabled", "stale", "reset_pending_refresh", "unknown", "identity_changed"} {
		if historyCandidateReason(reason) != reason {
			t.Fatal(reason)
		}
	}
	if historyCandidateReason("private-alias") != "unknown" {
		t.Fatal("arbitrary reason")
	}
}

func TestHistoryDemandBoundariesAndGaps(t *testing.T) {
	end := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	a := routingArchive{coverageStart: end.Add(-time.Hour), dropped: 10}
	ref := "opaque"
	a.add(routeEvent{Kind: "pick", At: end.Add(-15 * time.Minute), Account: ref, Candidates: []historyCandidate{{Account: ref, Reason: "ready"}}})
	a.add(routeEvent{Kind: "no_pick", At: end.Add(-time.Minute), Candidates: []historyCandidate{{Account: ref, Reason: "not_offered"}}, CandidatesTruncated: true})
	a.add(routeEvent{Kind: "pick", At: end, Candidates: []historyCandidate{{Account: ref, Reason: "exhausted"}}})
	a.add(routeEvent{Kind: "reset", At: end.Add(time.Second), Account: ref, ResetAt: &end})
	x := a.page(end.Add(time.Second), 0).Events[0]
	if d := x.Demand; d == nil || d.Partial || d.Picks != 1 || d.Selected != 1 || d.Eligible != 1 || d.NotOffered != 0 {
		t.Fatalf("bad demand: %+v", d)
	}
	raw, err := json.Marshal(x)
	if err != nil {
		t.Fatal(err)
	}
	var restored routeEvent
	if err = json.Unmarshal(raw, &restored); err != nil || restored.Demand == nil || restored.Demand.Eligible != 1 {
		t.Fatalf("roundtrip %s %v", raw, err)
	}
	b := routingArchive{coverageStart: end.Add(-time.Hour)}
	b.add(routeEvent{Kind: "pick", At: end.Add(-time.Second), CandidatesTruncated: true})
	b.add(routeEvent{Kind: "reset", At: end.Add(2 * time.Second), Account: ref, ResetAt: &end})
	if d := b.page(end.Add(2*time.Second), 0).Events[0].Demand; !d.Partial || d.Unknown != 1 {
		t.Fatalf("missing evidence: %+v", d)
	}
}

func TestHistoryEvidenceDiskRoundTrip(t *testing.T) {
	requirePrivateState(t)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	now := time.Now().UTC()
	a := routingArchive{}
	a.open(root, now)
	a.add(routeEvent{Kind: "pick", At: now, Candidates: []historyCandidate{{Account: "0123456789abcdef", Reason: "stale"}}})
	a.flush(now)
	b := routingArchive{}
	b.open(root, now.Add(time.Second))
	events := b.page(now.Add(time.Second), 0).Events
	if b.storageError || len(events) != 1 || events[0].Candidates[0].Reason != "stale" {
		t.Fatalf("disk: %+v error %v", events, b.storageError)
	}
}

func TestHistoryLimitsAndModelPrivacy(t *testing.T) {
	states := map[string]accountState{}
	for i := 0; i < historyCandidateLimit+1; i++ {
		states[fmt.Sprint(i)] = accountState{Snapshot: &quotaSnapshot{warmupAccountKey: warmupMemberKey("space", fmt.Sprint(i))}}
	}
	c, truncated := historyCandidates(pluginapi.SchedulerPickRequest{}, decision{}, states)
	if !truncated || len(c) != historyCandidateLimit {
		t.Fatalf("cap %d %v", len(c), truncated)
	}
	for _, model := range []string{"gpt-5-private-alias", "gpt-5.2-secret", "gpt-test", "o3-private"} {
		if historyModel(model) != "other" {
			t.Fatal(model)
		}
	}
	if historyModel("gpt-5.2-codex") != "gpt-5.2-codex" || routeModel("gpt-5-private-a") == routeModel("gpt-5-private-b") {
		t.Fatal("model identity")
	}
	event := routeEvent{Kind: "pick", At: time.Now(), Model: "gpt-5.2-codex", Candidates: c}
	raw, _ := json.Marshal(event)
	if len(raw)*chunkSize > 2<<20 {
		t.Fatalf("chunk bound %d", len(raw)*chunkSize)
	}
}
