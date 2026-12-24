package main

import (
	"container/heap"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	deliveryTTL          = 5 * time.Minute
	deliveryLimit        = 4096
	deliveryCleanup      = 16
	deliveryBloomMinutes = 6
)

// The expiry heap bounds cleanup work per pick. Bloom buckets remember IDs we
// could not store at saturation; false positives only discard observations.
type deliveryMemory struct {
	entries  map[string]*deliveryEntry
	expiry   deliveryHeap
	rejected [deliveryBloomMinutes]deliveryBloom
}

type deliveryBloom struct {
	minute int64
	valid  bool
	bits   [256]uint64
}

type deliveryEntry struct {
	until                               time.Time
	account, identity, model, selection string
	consumed                            bool
	index                               int
}

type deliveryHeap []*deliveryEntry

func (h deliveryHeap) Len() int           { return len(h) }
func (h deliveryHeap) Less(i, j int) bool { return h[i].until.Before(h[j].until) }
func (h deliveryHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].index = i; h[j].index = j }
func (h *deliveryHeap) Push(x any)        { e := x.(*deliveryEntry); e.index = len(*h); *h = append(*h, e) }
func (h *deliveryHeap) Pop() any {
	old := *h
	n := len(old)
	e := old[n-1]
	old[n-1] = nil
	e.index = -1
	*h = old[:n-1]
	return e
}

func (m *deliveryMemory) rejectedID(id string, now time.Time, add bool) bool {
	minute := now.Unix() / 60
	sum := sha256.Sum256([]byte(id))
	var positions [4]uint16
	for i := range positions {
		positions[i] = binary.LittleEndian.Uint16(sum[2*i:]) % (256 * 64)
	}
	found := false
	for i := range m.rejected {
		b := &m.rejected[i]
		if !b.valid || b.minute > minute || minute-b.minute >= deliveryBloomMinutes {
			continue
		}
		match := true
		for _, p := range positions {
			if b.bits[p/64]&(uint64(1)<<(p%64)) == 0 {
				match = false
				break
			}
		}
		found = found || match
	}
	if add || found {
		i := int((minute%deliveryBloomMinutes + deliveryBloomMinutes) % deliveryBloomMinutes)
		b := &m.rejected[i]
		if !b.valid || b.minute != minute {
			*b = deliveryBloom{minute: minute, valid: true}
		}
		for _, p := range positions {
			b.bits[p/64] |= uint64(1) << (p % 64)
		}
	}
	return found
}

func deliveryIdentity(id string, s accountState) string {
	if s.Index == "" || s.Snapshot == nil || s.Snapshot.ambiguous || !validWarmupKey(s.Snapshot.warmupAccountKey) {
		return ""
	}
	q := s.Snapshot
	return accountFingerprint("delivery-identity\x00" + id + "\x00" + s.Index + "\x00" + s.Provider + "\x00" + s.Stamp + "\x00" + q.Identity + "\x00" + q.warmupAccountKey + "\x00" + q.tokenDigest)
}

// Called under engine.mu for every pick, even picks we cannot attribute.
func (e *engine) rememberDeliveryLocked(req pluginapi.SchedulerPickRequest, d decision, now time.Time) {
	id, _ := req.Options.Metadata[pluginapi.SelectionIDMetadataKey].(string)
	selection := eventRef(id, false)
	if selection == "" {
		return
	}
	mem := &e.deliveries
	if old, ok := mem.entries[selection]; ok {
		if now.Before(old.until) {
			old.consumed = true
			old.until = now.Add(deliveryTTL)
			heap.Fix(&mem.expiry, old.index)
			return
		}
		heap.Remove(&mem.expiry, old.index)
		delete(mem.entries, selection)
	}
	for i := 0; i < deliveryCleanup && len(mem.expiry) > 0 && !now.Before(mem.expiry[0].until); i++ {
		old := heap.Pop(&mem.expiry).(*deliveryEntry)
		delete(mem.entries, old.selection)
	}
	if mem.rejectedID(selection, now, false) {
		return
	}
	if len(mem.entries) >= deliveryLimit {
		mem.rejectedID(selection, now, true)
		return
	}
	if mem.entries == nil {
		mem.entries = make(map[string]*deliveryEntry)
	}
	entry := &deliveryEntry{until: now.Add(deliveryTTL), selection: selection, consumed: true}
	if req.Stream && providerOnly(req, "codex") && d.AuthID != "" {
		s, ok := e.states[d.AuthID]
		matches := 0
		var selected pluginapi.SchedulerAuthCandidate
		for _, c := range req.Candidates {
			if c.ID == d.AuthID {
				matches++
				selected = c
			}
		}
		identity := deliveryIdentity(d.AuthID, s)
		if ok && s.Provider == "codex" && matches == 1 && identity != "" {
			member, offeredIdentity := selected.Attributes["qfr_member"], candidateIdentity(selected)
			q := s.Snapshot
			proved := (member != "" || offeredIdentity != "" && q.Identity != "") &&
				(member == "" || member == q.warmupAccountKey) && (offeredIdentity == "" || offeredIdentity == q.Identity)
			if proved {
				entry.account = accountFingerprint("delivery-account\x00" + d.AuthID)
				entry.identity = identity
				entry.model = historyModel(routeModel(req.Model))
				entry.consumed = false
			}
		}
	}
	mem.entries[selection] = entry
	heap.Push(&mem.expiry, entry)
}

func (e *engine) handleDelivery(raw []byte) {
	var req struct {
		SelectionID string `json:"selection_id"`
		Outcome     string `json:"outcome"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return
	}
	switch req.Outcome {
	case "empty_stream", "failed_before_output", "forwarded", "interrupted":
	default:
		return
	}
	selection := eventRef(req.SelectionID, false)
	if selection == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	entry, ok := e.deliveries.entries[selection]
	if !ok || entry.consumed || !now.Before(entry.until) {
		return
	}
	entry.consumed = true
	var account string
	matches := 0
	for id, s := range e.states {
		if accountFingerprint("delivery-account\x00"+id) == entry.account && deliveryIdentity(id, s) == entry.identity {
			account = accountRef(id, s)
			matches++
		}
	}
	if matches != 1 {
		return
	}
	e.archive.add(routeEvent{Kind: "delivery", At: now, Outcome: req.Outcome, Account: account, Model: entry.model, Selection: entry.selection})
}
