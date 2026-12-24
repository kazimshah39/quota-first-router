package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const deliveryTestID = "123e4567-e89b-42d3-a456-123456789000"

func deliveryFixture() (*engine, pluginapi.SchedulerPickRequest, *time.Time) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := newEngine(nil, nil, config{})
	e.now = func() time.Time { return now }
	member := warmupMemberKey("workspace", "member")
	e.states["account"] = accountState{Index: "index", Provider: "codex", Stamp: "first", Snapshot: &quotaSnapshot{Identity: candidateIdentity(pluginapi.SchedulerAuthCandidate{Provider: "codex", Metadata: map[string]any{"account_id": "member"}}), warmupAccountKey: member}}
	req := pluginapi.SchedulerPickRequest{Provider: "codex", Model: "gpt-5", Stream: true, Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "account", Provider: "codex", Attributes: map[string]string{"qfr_member": member}}}}
	req.Options.Metadata = map[string]any{pluginapi.SelectionIDMetadataKey: deliveryTestID}
	return e, req, &now
}

func deliveryPick(e *engine, req pluginapi.SchedulerPickRequest) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rememberDeliveryLocked(req, decision{AuthID: "account"}, e.now())
}

func deliverySend(e *engine, id, outcome string) {
	raw, _ := json.Marshal(map[string]string{"selection_id": id, "outcome": outcome})
	e.handleDelivery(raw)
}

func deliveryEvents(e *engine) []*routeEvent {
	var events []*routeEvent
	for _, x := range e.archive.page(e.now(), 0).Events {
		if x.Kind == "delivery" {
			events = append(events, x)
		}
	}
	return events
}

func TestDeliveryRuntimeNoopEnvelope(t *testing.T) {
	p := &pluginRuntime{}
	for _, raw := range [][]byte{nil, []byte(`{`), []byte(`{"selection_id":"unknown","outcome":"forwarded"}`)} {
		var envelope struct {
			OK bool `json:"ok"`
		}
		if err := json.Unmarshal(p.handle("routing.delivery", raw), &envelope); err != nil || !envelope.OK {
			t.Fatalf("invalid envelope: %+v, %v", envelope, err)
		}
	}
}

func TestDeliveryBeforePickIsNoop(t *testing.T) {
	e, req, _ := deliveryFixture()
	deliverySend(e, deliveryTestID, "forwarded")
	if len(deliveryEvents(e)) != 0 {
		t.Fatal("accepted delivery before pick")
	}
	deliveryPick(e, req)
	deliverySend(e, deliveryTestID, "interrupted")
	if events := deliveryEvents(e); len(events) != 1 || events[0].Outcome != "interrupted" {
		t.Fatalf("events: %+v", events)
	}
}

func TestDeliveryOrderAndUsageIndependence(t *testing.T) {
	for _, usageFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(usageFirst), func(t *testing.T) {
			e, req, _ := deliveryFixture()
			deliveryPick(e, req)
			usage := func() {
				e.accountUsage(pluginapi.UsageRecord{AuthID: "account", AuthIndex: "index", SelectionID: deliveryTestID, Failed: true})
			}
			if usageFirst {
				usage()
			}
			deliverySend(e, deliveryTestID, "empty_stream")
			if !usageFirst {
				usage()
			}
			deliverySend(e, deliveryTestID, "forwarded")
			events := deliveryEvents(e)
			if len(events) != 1 || events[0].Outcome != "empty_stream" || events[0].Account != accountRef("account", e.states["account"]) || events[0].Selection != eventRef(deliveryTestID, false) || events[0].Model != "gpt-5" {
				t.Fatalf("events: %+v", events)
			}
		})
	}
}

func TestDeliveryIdentityProof(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mutate   func(*pluginapi.SchedulerAuthCandidate)
		accepted bool
	}{
		{"matching member", func(c *pluginapi.SchedulerAuthCandidate) {}, true},
		{"matching credential", func(c *pluginapi.SchedulerAuthCandidate) {
			c.Attributes = nil
			c.Metadata = map[string]any{"account_id": "member"}
		}, true},
		{"no proof", func(c *pluginapi.SchedulerAuthCandidate) { c.Attributes = nil }, false},
		{"replaced member", func(c *pluginapi.SchedulerAuthCandidate) {
			c.Attributes["qfr_member"] = warmupMemberKey("workspace", "other")
		}, false},
		{"replaced credential", func(c *pluginapi.SchedulerAuthCandidate) {
			c.Attributes = nil
			c.Metadata = map[string]any{"account_id": "other"}
		}, false},
		{"conflicting credential", func(c *pluginapi.SchedulerAuthCandidate) { c.Metadata = map[string]any{"account_id": "other"} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, req, _ := deliveryFixture()
			tc.mutate(&req.Candidates[0])
			deliveryPick(e, req)
			deliverySend(e, deliveryTestID, "forwarded")
			if got := len(deliveryEvents(e)) == 1; got != tc.accepted {
				t.Fatalf("accepted = %v", got)
			}
		})
	}
}

func deliveryID(n int) string { return fmt.Sprintf("123e4567-e89b-42d3-a456-%012x", n) }

func TestDeliverySaturationRecoversAndRejectsUntrackedReuse(t *testing.T) {
	e, req, now := deliveryFixture()
	for i := 0; i < deliveryLimit; i++ {
		req.Options.Metadata[pluginapi.SelectionIDMetadataKey] = deliveryID(i)
		deliveryPick(e, req)
	}
	lost := deliveryID(deliveryLimit)
	req.Options.Metadata[pluginapi.SelectionIDMetadataKey] = lost
	deliveryPick(e, req)
	// Keep traffic arriving, including a retry just before old entries expire.
	for i := 1; i <= 4; i++ {
		*now = now.Add(time.Minute)
		req.Options.Metadata[pluginapi.SelectionIDMetadataKey] = deliveryID(deliveryLimit + i)
		deliveryPick(e, req)
	}
	req.Options.Metadata[pluginapi.SelectionIDMetadataKey] = lost
	deliveryPick(e, req)
	*now = now.Add(time.Minute)
	// A rejected selection cannot be reintroduced while its callback may arrive.
	deliveryPick(e, req)
	deliverySend(e, lost, "forwarded")
	if len(deliveryEvents(e)) != 0 {
		t.Fatal("untracked duplicate attributed")
	}
	fresh := deliveryID(deliveryLimit + 100)
	req.Options.Metadata[pluginapi.SelectionIDMetadataKey] = fresh
	deliveryPick(e, req)
	deliverySend(e, fresh, "forwarded")
	if len(deliveryEvents(e)) != 1 {
		t.Fatal("did not recover under traffic")
	}
	if len(e.deliveries.entries) > deliveryLimit || len(e.deliveries.expiry) != len(e.deliveries.entries) {
		t.Fatal("unbounded memory")
	}
}

func TestDeliveryNoops(t *testing.T) {
	for _, name := range []string{"malformed", "unknown", "expired", "replaced", "ambiguous_snapshot", "ambiguous_pick", "nonstream", "duplicate_pick", "duplicate_after_delivery"} {
		t.Run(name, func(t *testing.T) {
			e, req, now := deliveryFixture()
			if name == "nonstream" {
				req.Stream = false
			}
			if name == "ambiguous_pick" {
				req.Candidates = append(req.Candidates, req.Candidates[0])
			}
			if name == "ambiguous_snapshot" {
				e.states["account"].Snapshot.ambiguous = true
			}
			deliveryPick(e, req)
			switch name {
			case "malformed":
				e.handleDelivery([]byte(`{"selection_id":`))
				deliverySend(e, deliveryTestID, "bad")
				if len(deliveryEvents(e)) != 0 {
					t.Fatal("invalid delivery accepted")
				}
				deliverySend(e, deliveryTestID, "forwarded")
				if len(deliveryEvents(e)) != 1 {
					t.Fatal("invalid delivery consumed pick")
				}
				return
			case "unknown":
				deliverySend(e, "123e4567-e89b-42d3-a456-123456789001", "forwarded")
			case "expired":
				*now = now.Add(deliveryTTL)
			case "replaced":
				s := e.states["account"]
				s.Stamp = "replaced"
				e.states["account"] = s
			case "duplicate_pick":
				deliveryPick(e, req)
			case "duplicate_after_delivery":
				deliverySend(e, deliveryTestID, "forwarded")
				deliveryPick(e, req)
				deliverySend(e, deliveryTestID, "interrupted")
				if len(deliveryEvents(e)) != 1 {
					t.Fatal("duplicate accepted")
				}
				return
			}
			if name != "unknown" {
				deliverySend(e, deliveryTestID, "forwarded")
			}
			if len(deliveryEvents(e)) != 0 {
				t.Fatal("unexpected delivery")
			}
		})
	}
}
