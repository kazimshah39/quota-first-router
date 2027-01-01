package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const codexRoutingPath = "/v8/management/routing/codex-quota"

type quotaReading struct {
	Used float64 `json:"used"`
	End  int64   `json:"end"`
}

type routingObservation struct {
	ID       string        `json:"auth_id"`
	Index    string        `json:"auth_index"`
	Member   string        `json:"member"`
	Digest   string        `json:"token_digest"`
	Started  time.Time     `json:"started"`
	Read     time.Time     `json:"read"`
	Five     *quotaReading `json:"five,omitempty"`
	Week     *quotaReading `json:"week,omitempty"`
	Usable   bool          `json:"usable"`
	Capture  bool          `json:"capture,omitempty"`
	Redeemed string        `json:"redeemed,omitempty"`
}

type routingReply struct {
	Activity *hostActivity `json:"activity,omitempty"`
	Status   string        `json:"status"`
	Until    time.Time     `json:"until"`
	Guard    string        `json:"guard"`
}

func tokenDigest(c credential) string {
	digest := sha256.Sum256([]byte(c.AccessToken))
	return hex.EncodeToString(digest[:])
}

// Only the background poll and an explicitly confirmed redemption use this
// endpoint. The scheduler never waits for management or provider I/O.
func (e *engine) sendRoutingObservation(ctx context.Context, q routingObservation) (routingReply, bool) {
	if e.resetCPA == nil || q.Member == "" || q.Digest == "" {
		return routingReply{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		e.resetCPA.routingMu.Lock()
		if e.resetCPA.routingUnsupported {
			e.resetCPA.routingMu.Unlock()
			return routingReply{}, false
		}
		if e.resetCPA.routingSupported {
			e.resetCPA.routingMu.Unlock()
			r, ok, postErr := e.postRoutingObservation(ctx, q)
			if errors.Is(postErr, errRoutingUnsupported) {
				e.resetCPA.routingMu.Lock()
				e.resetCPA.routingUnsupported = true
				e.resetCPA.routingMu.Unlock()
			}
			return r, ok
		}
		if pending := e.resetCPA.routingPending; pending != nil {
			e.resetCPA.routingMu.Unlock()
			select {
			case <-ctx.Done():
				return routingReply{}, false
			case <-pending:
				continue
			}
		}
		pending := make(chan struct{})
		e.resetCPA.routingPending = pending
		e.resetCPA.routingMu.Unlock()

		r, ok, postErr := e.postRoutingObservation(ctx, q)
		unsupported := errors.Is(postErr, errRoutingUnsupported)
		e.resetCPA.routingMu.Lock()
		if ok {
			e.resetCPA.routingSupported = true
		}
		if unsupported {
			e.resetCPA.routingUnsupported = true
		}
		e.resetCPA.routingPending = nil
		close(pending)
		e.resetCPA.routingMu.Unlock()
		return r, ok
	}
}

func (e *engine) postRoutingObservation(ctx context.Context, q routingObservation) (routingReply, bool, error) {
	body, err := json.Marshal(q)
	if err != nil {
		return routingReply{}, false, nil
	}
	// CPA explicitly sends an empty status when clear. A missing or null
	// status is not confirmation that a sign-in requirement was resolved.
	r := routingReply{Status: "missing"}
	if err := e.resetCPA.request(ctx, http.MethodPost, codexRoutingPath, body, &r); err != nil {
		return routingReply{}, false, err
	}
	switch r.Status {
	case "", "sign_in", "cooldown", "checking", "trial_ready", "trial_running", "unavailable":
		return r, true, nil
	default:
		return routingReply{}, false, nil
	}
}

// A confirmed reset can precede the updated usage response. The optional
// pre-reset CPA guard is never obtained again during these checks.
type resetConfirmation struct {
	member, digest, guard string
	redeemedAt            time.Time
	checks                int
}

func (s *accountState) followReset(now time.Time, maxAge time.Duration) {
	pending := s.resetConfirmation
	if pending == nil {
		return
	}
	s.resetConfirmation = nil
	q := s.Snapshot
	// Only a successful, still-exhausted reading can extend the wait. In
	// particular, never retry a guard after a usable read or an I/O error.
	if s.LastError != "" || q == nil || q.warmupAccountKey != pending.member || q.tokenDigest != pending.digest ||
		!q.ReadAt.After(pending.redeemedAt) || q.availability("", now, maxAge) != "exhausted" {
		return
	}
	delays := [...]time.Duration{3 * time.Second, 7 * time.Second, 15 * time.Second, 25 * time.Second}
	if pending.checks >= len(delays) {
		return
	}
	next := now.Add(delays[pending.checks])
	if next.After(pending.redeemedAt.Add(time.Minute)) {
		return
	}
	if next.Before(s.NextRefresh) {
		s.NextRefresh = next
	}
	updated := *pending
	updated.checks++
	s.resetConfirmation = &updated
}

func (e *engine) captureResetCooldown(ctx context.Context, t resetTicket, c credential) string {
	digest := tokenDigest(c)
	r, ok := e.sendRoutingObservation(ctx, routingObservation{ID: t.id, Index: t.index, Member: t.member, Digest: digest, Capture: true})
	if !ok {
		return ""
	}
	return r.Guard
}

func (e *engine) observeRouting(ctx context.Context, id, index string, started time.Time, s quotaSnapshot, proof *resetConfirmation) (routingReply, bool) {
	now := e.now()
	q := routingObservation{ID: id, Index: index, Member: s.warmupAccountKey, Digest: s.tokenDigest, Started: started, Read: s.ReadAt, Five: s.recoveryFive, Week: s.recoveryWeek}
	q.Usable = !s.ambiguous && resetQuotaRestored(s, q.Member, started, now, min(e.cfg.MaxAge, 2*time.Minute))
	if q.Usable && proof != nil && proof.guard != "" && proof.member == q.Member && proof.digest == q.Digest && !started.Before(proof.redeemedAt) && now.Sub(proof.redeemedAt) < 2*time.Minute {
		q.Redeemed = proof.guard
	}
	return e.sendRoutingObservation(ctx, q)
}

func resetQuotaRestored(s quotaSnapshot, member string, after, now time.Time, maxAge time.Duration) bool {
	if s.Provider != "codex" || s.warmupAccountKey != member || !s.ReadAt.After(after) || !s.warmupProviderAllows || s.confirmedFree() ||
		s.availability("", now, maxAge) != "ready" {
		return false
	}
	hasRoom := func(w quotaWindow) bool {
		return w.Utilization != nil && *w.Utilization < 100 && (w.ResetsAt == nil || w.ResetsAt.After(now))
	}
	if s.FiveHour != nil && !hasRoom(*s.FiveHour) || s.Weekly.Utilization != nil && !hasRoom(s.Weekly) {
		return false
	}
	for _, w := range s.Windows {
		if !hasRoom(w) {
			return false
		}
	}
	for _, windows := range s.Models {
		for _, w := range windows {
			if !hasRoom(w) {
				return false
			}
		}
	}
	return true
}
