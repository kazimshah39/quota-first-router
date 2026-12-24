package main

import (
	"context"
	"time"
)

// Claim the single probe slot. Reset redemption waits while it is held.
func (e *engine) prepareWarmupDispatch(ctx context.Context, c warmupCandidate, cred credential) bool {
	digest := tokenDigest(cred)
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ready := e.warmupDispatchStateLocked(ctx, c, digest, e.now(), false); !ready {
		return false
	}
	e.warmupInFlight = c.key
	return true
}

// Recheck identity and readiness before preparing, after preparing and after
// the CPA commit. Only the owner of the probe slot may continue.
func (e *engine) warmupDispatchStateLocked(ctx context.Context, c warmupCandidate, digest string, now time.Time, ownsSlot bool) (accountState, bool) {
	if ctx.Err() != nil || (ownsSlot && e.warmupInFlight != c.key) || (!ownsSlot && e.warmupInFlight != "") {
		return accountState{}, false
	}
	s, ready := e.warmupReadyStateLocked(c, now)
	if !ready || (s.Snapshot.tokenDigest != "" && s.Snapshot.tokenDigest != digest) {
		return s, false
	}
	return s, true
}

func (e *engine) warmupDispatchStillReady(ctx context.Context, c warmupCandidate, cred credential) bool {
	digest := tokenDigest(cred)
	e.mu.RLock()
	defer e.mu.RUnlock()
	_, ready := e.warmupDispatchStateLocked(ctx, c, digest, e.now(), true)
	return ready
}

func (e *engine) beginWarmupDispatch(ctx context.Context, c warmupCandidate, cred credential) (time.Time, bool) {
	digest := tokenDigest(cred)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	s, ready := e.warmupDispatchStateLocked(ctx, c, digest, now, true)
	if !ready {
		return time.Time{}, false
	}
	s.learning.local = now
	e.states[c.id] = s
	return now, true
}

func (e *engine) finishWarmupDispatch(c warmupCandidate) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.warmupInFlight == c.key {
		e.warmupInFlight = ""
	}
}
