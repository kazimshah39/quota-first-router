package main

import (
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// A usage callback proves activity, never inactivity. Only the matched host
// can attest that no work crossed the dispatch boundary between two polls.
type hostActivity struct {
	Epoch    string `json:"epoch"`
	Sequence uint64 `json:"sequence"`
	Active   int    `json:"active"`
}

type usageTotals struct {
	Completed uint64 `json:"completed"`
	Failed    uint64 `json:"failed"`
	Input     uint64 `json:"input_tokens"`
	Output    uint64 `json:"output_tokens"`
	Cached    uint64 `json:"cached_tokens"`
}

type demandBucket struct {
	minute        int64
	calls, tokens float64
}

type reservation struct {
	model    string
	key      string
	authID   string
	index    string
	stamp    string
	until    time.Time
	finished time.Time
}

type localUsage struct {
	totals  usageTotals
	minutes [60]demandBucket
	seen    map[string]bool
	ids     [2048]string
	next    int
	pending map[string]reservation
}

func (s accountState) usageKey() string {
	if s.Snapshot != nil && s.Snapshot.warmupAccountKey != "" {
		return s.Snapshot.warmupAccountKey
	}
	return "index:" + s.Index
}

func (u *localUsage) duplicate(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	if u.seen == nil {
		u.seen = make(map[string]bool)
	}
	if u.seen[id] {
		return true
	}
	delete(u.seen, u.ids[u.next])
	u.ids[u.next] = id
	u.seen[id] = true
	u.next = (u.next + 1) % len(u.ids)
	return false
}

// Request IDs identify executions, not HTTP calls. Count each successful
// execution once, even for untraced/internally retried traffic.
func (e *engine) accountUsage(r pluginapi.UsageRecord) {
	e.mu.Lock()
	defer e.mu.Unlock()
	u, now := &e.usage, e.now()
	if u.duplicate(r.RequestID) {
		return
	}
	s, ok := e.states[r.AuthID]
	if ok && r.AuthIndex != "" && r.AuthIndex != s.Index {
		ok = false
	}
	e.recordExecution(r, s, ok, now)
	if p, found := u.pending[r.SelectionID]; found {
		if r.Failed || !ok || p.authID != r.AuthID || p.index != s.Index || p.stamp != s.Stamp || p.key != s.usageKey() {
			delete(u.pending, r.SelectionID)
		} else {
			// A finished request may not be visible in the current snapshot yet.
			p.finished = now
			p.until = now.Add(2 * time.Minute)
			u.pending[r.SelectionID] = p
		}
	}
	if ok {
		s.learning.local = now
	}
	if r.Failed {
		u.totals.Failed++
	} else {
		input, output := max(0, r.Detail.InputTokens), max(0, r.Detail.OutputTokens)
		u.totals.Completed++
		u.totals.Input += uint64(input)
		u.totals.Output += uint64(output)
		u.totals.Cached += uint64(min(input, max(0, r.Detail.CachedTokens)))
		minute := now.Unix() / 60
		b := &u.minutes[minute%60]
		if b.minute != minute {
			*b = demandBucket{minute: minute}
		}
		b.calls++
		b.tokens += float64(input) + float64(output)
		if ok {
			s.learning.calls++
			s.learning.tokens += float64(input) + float64(output)
		}
	}
	if ok {
		e.states[r.AuthID] = s
	}
}

// Recent load is measured in completed requests per five-minute slot and
// typical tokens/request. Never add cached or reasoning tokens twice.
func (u *localUsage) demand(now time.Time) (float64, float64) {
	var calls, weight, tokens float64
	for i := range 60 {
		minute := now.Unix()/60 - int64(i)
		b := u.minutes[minute%60]
		w := 1.0
		if i < 5 {
			w = 8
		} else if i < 15 {
			w = 3
		}
		weight += w
		if b.minute == minute {
			calls += w * b.calls
			tokens += w * b.tokens
		}
	}
	if calls == 0 {
		return 1, 0
	}
	return min(10000, max(0.1, 5*calls/weight)), tokens / calls
}

// Completed counts are a subset of total counts.
func (u *localUsage) counts(now time.Time) (map[string]int, map[string]int) {
	if len(u.pending) == 0 {
		return nil, nil
	}
	counts, completed := make(map[string]int), make(map[string]int)
	for _, p := range u.pending {
		if now.Before(p.until) {
			counts[p.key]++
			if !p.finished.IsZero() {
				completed[p.key]++
			}
		}
	}
	return counts, completed
}

func (u *localUsage) prune(now time.Time, key string, started time.Time) {
	for id, p := range u.pending {
		if !now.Before(p.until) || (key == p.key && !p.finished.IsZero() && started.After(p.finished)) {
			delete(u.pending, id)
		}
	}
}

// Drop reservations for replaced members as well as expired work. This also
// makes room in the bounded map even when quota reads are failing.
func (u *localUsage) pruneIdentities(now time.Time, states map[string]accountState) {
	for id, p := range u.pending {
		s, ok := states[p.authID]
		if !ok || !now.Before(p.until) || p.index != s.Index || p.stamp != s.Stamp || p.key != s.usageKey() {
			delete(u.pending, id)
		}
	}
}

func (e *engine) reserveLocked(req pluginapi.SchedulerPickRequest, d decision, now time.Time) {
	id, _ := req.Options.Metadata[pluginapi.SelectionIDMetadataKey].(string)
	if id == "" || len(id) > 128 || d.AuthID == "" {
		return
	}
	s := e.states[d.AuthID]
	key := s.usageKey()
	if key == "index:" {
		key = "id:" + d.AuthID
	}
	u := &e.usage
	if u.pending == nil {
		u.pending = make(map[string]reservation)
	}
	if len(u.pending) < 4096 {
		u.pending[id] = reservation{key: key, authID: d.AuthID, index: s.Index, stamp: s.Stamp, model: routeModel(req.Model), until: now.Add(5 * time.Minute)}
	}
}
