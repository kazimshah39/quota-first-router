package main

import (
	"testing"
	"time"
)

func TestAffinityRoutingScopedAndPin(t *testing.T) {
	e, r := contestedPool(60)
	r.Candidates = r.Candidates[:2]
	s := e.states["outside"]
	end := testNow.Add(70 * time.Minute)
	s.Snapshot.FiveHour.ResetsAt = &end
	e.states["outside"] = s
	r.Options.Metadata = map[string]any{"caller_scope": "a", "canonical_session_id": "one"}
	d, _ := affinityDigest(routeModel(r.Model), r)
	e.affinity.put(d, e.states["outside"].usageKey(), testNow)
	if got := e.pick(r); got.AuthID != "outside" {
		t.Fatalf("scoped pick: %+v", got)
	}
	r.Options.Metadata["canonical_session_id"] = "two"
	if got := e.pick(r); got.AuthID != "first" {
		t.Fatalf("different session: %+v", got)
	}
	r.Options.Metadata["canonical_session_id"] = "one"
	r.Options.Metadata["pinned_auth_id"] = "first"
	if got := e.pick(r); got.AuthID != "first" || e.last.Comparison == nil || e.last.Comparison.Basis != "pin" || e.last.Comparison.Alternative != nil {
		t.Fatalf("single-candidate pin: %+v comparison=%+v", got, e.last.Comparison)
	}
	delete(r.Options.Metadata, "pinned_auth_id")
	if got := e.pick(r); got.AuthID != "outside" {
		t.Fatalf("pin overwrote affinity: %+v", got)
	}
}

func TestAffinityBoundedLRU(t *testing.T) {
	var m affinityMemory
	var first [32]byte
	for i := 0; i < 2049; i++ {
		var d [32]byte
		d[0], d[1] = byte(i>>8), byte(i)
		if i == 0 {
			first = d
		}
		m.put(d, "account", testNow)
	}
	if len(m.entries) != 2048 || m.get(first, testNow) != "" {
		t.Fatal("LRU not bounded")
	}
}
