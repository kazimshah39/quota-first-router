package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

const (
	archiveTTL   = 7 * 24 * time.Hour
	pageSize     = 50
	chunkSize    = 512
	diskChunks   = 128
	memoryChunks = 8
)

// Immutable events in a ring. Only the worker writes, and only changed
// chunks. A management read never holds the scheduler lock during aggregation.
type routingArchive struct {
	mu            sync.Mutex
	root          *os.Root
	slots         []*routeEvent
	dirty         [diskChunks]bool
	next, dropped uint64
	count         int
	storageError  bool
	coverageStart time.Time
	recentPicks   []*routeEvent
	recentHead    int
	recentClock   time.Time
}

func chunkName(i int) string { return fmt.Sprintf("routing-%03d.json", i) }

type eventChunk struct {
	Dropped uint64        `json:"dropped"`
	Events  []*routeEvent `json:"events"`
}

// Called before the engine accepts work, under the private directory lock.
func (a *routingArchive) open(root *os.Root, now time.Time) {
	if root == nil {
		return
	}
	a.root = root
	// A restart is a gap: archived events cannot prove continuous coverage.
	a.coverageStart = now
	a.slots = make([]*routeEvent, diskChunks*chunkSize)
	for i := range diskChunks {
		name := chunkName(i)
		if _, err := root.Lstat(name); errors.Is(err, os.ErrNotExist) {
			continue
		}
		f, err := openWarmupRegular(root, name)
		if err != nil {
			a.storageError = true
			continue
		}
		const maxBytes = 2 << 20
		raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		f.Close()
		var block eventChunk
		if err != nil || len(raw) > maxBytes || json.Unmarshal(raw, &block) != nil || len(block.Events) > chunkSize {
			a.storageError = true
			continue
		}
		a.dropped = max(a.dropped, block.Dropped)
		for _, x := range block.Events {
			if x == nil || x.Sequence == 0 || x.Sequence >= 1<<53 || x.At.After(now) || x.At.IsZero() {
				a.storageError = true
				continue
			}
			slot := int((x.Sequence - 1) % uint64(len(a.slots)))
			if slot/chunkSize != i || a.slots[slot] != nil {
				a.storageError = true
				continue
			}
			a.next = max(a.next, x.Sequence)
			if !x.At.After(now.Add(-archiveTTL)) {
				a.dirty[i] = true
				continue
			}
			a.slots[slot] = x
		}
	}
	// A crash can leave a hole between independently replaced pages. Never
	// present an old generation as if it belonged to the current one.
	for i, x := range a.slots {
		if x == nil {
			continue
		}
		if a.next-x.Sequence >= uint64(len(a.slots)) {
			a.slots[i] = nil
			a.dirty[i/chunkSize] = true
			continue
		}
		a.count++
	}
}

func (a *routingArchive) add(x routeEvent) {
	if x.Provider == "" {
		x.Provider = "codex"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.slots == nil {
		a.slots = make([]*routeEvent, memoryChunks*chunkSize)
	}
	if a.coverageStart.IsZero() {
		a.coverageStart = x.At
	}
	if !a.recentClock.IsZero() && x.At.Before(a.recentClock) {
		// Wall-clock reversals break time-ordered pruning; mark coverage from
		// the latest known time rather than claim a complete window.
		if a.recentClock.After(a.coverageStart) {
			a.coverageStart = a.recentClock
		}
	}
	if x.At.After(a.recentClock) {
		a.recentClock = x.At
	}
	cutoff := a.recentClock.Add(-20 * time.Minute)
	for a.recentHead < len(a.recentPicks) && a.recentPicks[a.recentHead].At.Before(cutoff) {
		a.recentPicks[a.recentHead] = nil
		a.recentHead++
	}
	if a.recentHead > 1024 && a.recentHead*2 >= len(a.recentPicks) {
		a.recentPicks = append([]*routeEvent(nil), a.recentPicks[a.recentHead:]...)
		a.recentHead = 0
	}
	if x.Kind == "early_refill" {
		members := make(map[string]struct{})
		cutoff := x.At.Add(-10 * time.Minute)
		for _, event := range a.slots {
			if event != nil && event.Kind == "early_refill" && event.Window == x.Window &&
				event.MemberRef != "" && event.MemberRef != x.MemberRef &&
				!event.At.Before(cutoff) && !event.At.After(x.At) {
				members[event.MemberRef] = struct{}{}
			}
		}
		count := len(members)
		x.RelatedMembers = &count
	}
	i := int(a.next % uint64(len(a.slots)))
	if old := a.slots[i]; old == nil {
		a.count++
	} else if old.At.After(x.At.Add(-archiveTTL)) {
		a.dropped++
		if old.At.After(a.coverageStart) {
			a.coverageStart = old.At.Add(time.Nanosecond)
		}
	}
	if x.Kind == "reset" {
		// A reset occupies this slot, so do not count the pick it replaces.
		if a.slots[i] != nil && a.slots[i].Kind == "pick" {
			seq := a.slots[i].Sequence
			for j := a.recentHead; j < len(a.recentPicks); j++ {
				if a.recentPicks[j].Sequence == seq {
					a.recentPicks = append(a.recentPicks[:j], a.recentPicks[j+1:]...)
					break
				}
			}
		}
		if cutoff.After(a.coverageStart) {
			a.coverageStart = cutoff
		}
		x.Demand = a.demandForReset(x)
	}
	a.next++
	x.Sequence = a.next
	a.slots[i] = &x
	if x.Kind == "pick" {
		if x.At.Before(cutoff) {
			if a.recentClock.After(a.coverageStart) {
				a.coverageStart = a.recentClock
			}
		} else {
			a.recentPicks = append(a.recentPicks, &x)
		}
	}
	// A busy window can wrap the journal before the time cutoff.
	for len(a.recentPicks)-a.recentHead > len(a.slots) {
		old := a.recentPicks[a.recentHead]
		if old.At.After(a.coverageStart) {
			a.coverageStart = old.At.Add(time.Nanosecond)
		}
		a.recentPicks[a.recentHead] = nil
		a.recentHead++
	}
	a.dirty[i/chunkSize] = true
}

func (a *routingArchive) run(ctx context.Context, now func() time.Time) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			a.flush(now())
			return
		case <-tick.C:
			a.flush(now())
		}
	}
}

func (a *routingArchive) flush(now time.Time) {
	cutoff := now.Add(-archiveTTL)
	a.mu.Lock()
	chunks := len(a.slots) / chunkSize
	a.mu.Unlock()
	for i := 0; i < chunks; i++ {
		a.mu.Lock()
		slots := a.slots[i*chunkSize : (i+1)*chunkSize]
		for j, x := range slots {
			if x != nil && !x.At.After(cutoff) {
				slots[j] = nil
				a.count--
				a.dirty[i] = true
			}
		}
		if a.root == nil || !a.dirty[i] {
			a.mu.Unlock()
			continue
		}
		block := eventChunk{Dropped: a.dropped}
		for _, x := range slots {
			if x != nil {
				block.Events = append(block.Events, x)
			}
		}
		a.dirty[i] = false
		a.mu.Unlock()
		var err error
		if len(block.Events) == 0 {
			err = a.root.Remove(chunkName(i))
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		} else {
			var raw []byte
			raw, err = json.Marshal(block)
			if err == nil && len(raw) > 2<<20 {
				err = errors.New("history chunk too large")
			}
			if err == nil {
				err = writePrivateState(a.root, chunkName(i), raw)
			}
		}
		if err != nil {
			a.mu.Lock()
			a.dirty[i] = true
			a.storageError = true
			a.mu.Unlock()
		}
	}
}

func (a *routingArchive) page(now time.Time, before uint64) historyPage {
	page := historyPage{Events: []*routeEvent{}, Accounts: map[string]string{}, ByAccount: map[string]*routeSummary{}}
	a.mu.Lock()
	page.Persistent = a.root != nil
	page.StorageError = a.storageError
	page.Dropped = a.dropped
	// Copy pointers in sequence order. Do not depend on wall-clock ordering.
	events := make([]*routeEvent, 0, a.count)
	for n := a.next; n > 0 && a.next-n < uint64(len(a.slots)); n-- {
		if x := a.slots[(n-1)%uint64(len(a.slots))]; x != nil {
			events = append(events, x)
		}
	}
	a.mu.Unlock()
	cutoff := now.Add(-archiveTTL)
	for _, x := range events {
		if !x.At.After(cutoff) {
			continue
		}
		page.Oldest = &x.At
		page.Summary.add(x)
		if x.Account != "" {
			s := page.ByAccount[x.Account]
			if s == nil && len(page.ByAccount) < monitorAccountLimit {
				s = &routeSummary{}
				page.ByAccount[x.Account] = s
			}
			if s != nil {
				s.add(x)
			}
		}
		if before != 0 && x.Sequence >= before {
			continue
		}
		if len(page.Events) < pageSize {
			// Member correlation is private journal data, not a monitor identifier.
			visible := *x
			visible.MemberRef = ""
			page.Events = append(page.Events, &visible)
		} else {
			page.NextBefore = page.Events[pageSize-1].Sequence
		}
	}
	return page
}
