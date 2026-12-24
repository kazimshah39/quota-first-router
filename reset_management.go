package main

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const resetCreditsPath = "/v0/management/plugins/" + pluginID + "/reset-credits"
const maxResetTickets = 128

type resetTicket struct {
	index, id, member, credit string
	expires                   time.Time
}

type resetActionResult struct {
	Code        string             `json:"code"`
	ConfirmedAt *time.Time         `json:"confirmed_at,omitempty"`
	Count       *int               `json:"available_count,omitempty"`
	Ticket      string             `json:"ticket,omitempty"`
	Credits     *[]resetCreditView `json:"credits,omitempty"`
}

type resetTarget struct {
	credential credential
	id, member string
}

// Only use known Codex roster entries with a freshly validated OAuth member.
// An old dialog must never apply to a different member replacing that file.
func (e *engine) resetTarget(index, expectedID, expectedMember string) (resetTarget, bool) {
	e.mu.RLock()
	state, ok := e.states[expectedID]
	eligible := ok && e.listErr == "" && state.Index == index && state.Provider == "codex" &&
		state.Snapshot != nil && state.Snapshot.warmupAccountKey == expectedMember
	e.mu.RUnlock()
	if !eligible || expectedMember == "" {
		return resetTarget{}, false
	}
	raw, err := e.host.Get(index)
	var c credential
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Type != "codex" || c.Disabled || c.BaseURL != "" || c.warmupMemberKey() != expectedMember {
		return resetTarget{}, false
	}
	if c.ProxyURL == "" {
		c.ProxyURL = e.cfg.ProxyURL
	}
	return resetTarget{c, expectedID, expectedMember}, true
}

func (e *engine) resetAccount(index string) (string, string, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var id, member string
	for name, state := range e.states {
		if state.Index != index {
			continue
		}
		if id != "" || state.Snapshot == nil || state.Snapshot.warmupAccountKey == "" {
			return "", "", false
		}
		id, member = name, state.Snapshot.warmupAccountKey
	}
	return id, member, id != ""
}

func (e *engine) checkReset(ctx context.Context, index string, observedAt int64) (int, resetActionResult) {
	select {
	case e.resetSlots <- struct{}{}:
		defer func() { <-e.resetSlots }()
	default:
		return 429, resetActionResult{Code: "try_later"}
	}
	id, member, ok := e.resetAccount(index)
	e.mu.RLock()
	state := e.states[id]
	e.mu.RUnlock()
	if state.resetConfirmation != nil {
		return 409, resetActionResult{Code: "reset_in_progress"}
	}
	if !ok || state.Snapshot == nil || state.Snapshot.ReadAt.UnixMilli() != observedAt {
		return 409, resetActionResult{Code: "account_changed"}
	}
	target, ok := e.resetTarget(index, id, member)
	if !ok {
		return 409, resetActionResult{Code: "account_changed"}
	}
	bank, err := e.resetProvider.read(ctx, target.credential)
	if err != nil {
		return 502, resetActionResult{Code: "reset_credits_unavailable"}
	}
	if ctx.Err() != nil {
		return 409, resetActionResult{Code: "check_again"}
	}
	now := e.now()
	credit := bank.selectCredit("", now)
	if credit.ID == "" {
		rows := bank.creditViews("", now)
		return 200, resetActionResult{Code: "no_eligible_credit", Count: bank.Count, Credits: &rows}
	}
	expires := now.Add(resetTicketLifetime)
	if credit.ExpiresAt != nil && credit.ExpiresAt.Before(expires) {
		expires = *credit.ExpiresAt
	}
	ticket := newResetTicket()
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, t := range e.resetTickets {
		if !now.Before(t.expires) {
			delete(e.resetTickets, k)
		}
	}
	if len(e.resetTickets) >= maxResetTickets {
		return 429, resetActionResult{Code: "try_later"}
	}
	e.resetTickets[ticket] = resetTicket{index, id, member, credit.ID, expires}
	rows := bank.creditViews(credit.ID, now)
	return 200, resetActionResult{Code: "ready", Count: bank.Count, Ticket: ticket, Credits: &rows}
}

func (e *engine) useReset(ctx context.Context, ticket string) (int, resetActionResult) {
	e.mu.Lock()
	t, ok := e.resetTickets[ticket]
	if !ok || !e.now().Before(t.expires) {
		delete(e.resetTickets, ticket)
		e.mu.Unlock()
		return 409, resetActionResult{Code: "check_again"}
	}
	select {
	case e.resetSlots <- struct{}{}:
		defer func() { <-e.resetSlots }()
	default:
		e.mu.Unlock()
		return 429, resetActionResult{Code: "try_later"}
	}
	if e.resetBusy[t.member] || e.states[t.id].resetConfirmation != nil || e.warmupInFlight == t.member {
		e.mu.Unlock()
		return 409, resetActionResult{Code: "reset_in_progress"}
	}
	delete(e.resetTickets, ticket)
	e.resetBusy[t.member] = true
	e.mu.Unlock()
	busy := true
	defer func() {
		if busy {
			e.mu.Lock()
			delete(e.resetBusy, t.member)
			e.mu.Unlock()
		}
	}()
	target, ok := e.resetTarget(t.index, t.id, t.member)
	if !ok {
		return 409, resetActionResult{Code: "account_changed"}
	}
	bank, err := e.resetProvider.read(ctx, target.credential)
	if err != nil {
		return 502, resetActionResult{Code: "reset_credits_unavailable"}
	}
	if bank.selectCredit(t.credit, e.now()).ID == "" {
		return 409, resetActionResult{Code: "no_eligible_credit", Count: bank.Count}
	}
	digest := tokenDigest(target.credential)
	guard := e.captureResetCooldown(ctx, t, target.credential)
	if !e.now().Before(t.expires) || ctx.Err() != nil {
		return 409, resetActionResult{Code: "check_again"}
	}
	if target, ok = e.resetTarget(t.index, t.id, t.member); !ok {
		return 409, resetActionResult{Code: "account_changed"}
	}
	// Invalidate outstanding confirmations for this exact credit. A new
	// explicit check can reuse its original, stable provider idempotency key.
	e.mu.Lock()
	for k, other := range e.resetTickets {
		if other.member == t.member && other.credit == t.credit {
			delete(e.resetTickets, k)
		}
	}
	e.mu.Unlock()
	code := e.resetProvider.redeem(ctx, target.credential, t.member, t.credit)
	result := resetActionResult{Code: code}
	var proof *resetConfirmation
	if code == "reset" {
		now := e.now()
		result.ConfirmedAt = &now
		redeemedDigest := tokenDigest(target.credential)
		if redeemedDigest != digest {
			guard = ""
		}
		proof = &resetConfirmation{member: t.member, digest: redeemedDigest, guard: guard, redeemedAt: now}
		e.endRedeemedPriority(t)
	}
	busy = false // scheduleResetRefresh clears the marker with the new revision.
	e.scheduleResetRefresh(t, proof)
	return 200, result
}

func (e *engine) scheduleResetRefresh(t resetTicket, proof *resetConfirmation) {
	e.mu.Lock()
	// Publish the end of redemption together with the new refresh revision.
	// An immediate post-reset read must not see the old busy marker.
	delete(e.resetBusy, t.member)
	s, ok := e.states[t.id]
	if ok && s.Index == t.index && s.Snapshot != nil && s.Snapshot.warmupAccountKey == t.member {
		s.NextRefresh = time.Time{}
		s.resetRefresh++
		s.learning = memberLearning{}
		s.resetConfirmation = proof
		s.routingConfirmed = false
		s.priorityKey = ""
		// A manual reset is not a natural rollover or evidence of a warmup.
		s.WarmupWindow = warmupWindowState{key: t.member}
		s.WarmupCycle, s.WarmupFirstReady, s.WarmupSentAt = time.Time{}, time.Time{}, time.Time{}
		s.WarmupConfirmEnd, s.WarmupConfirmRead = time.Time{}, time.Time{}
		s.WarmupStatus = ""
		s.warmupCheckFailures = 0
		s.WarmupCooldown = time.Time{}
		e.states[t.id] = s
	}
	e.mu.Unlock()
	select {
	case e.quotaWake <- struct{}{}:
	default:
	}
}

func (p *pluginRuntime) resetManagement(req pluginapi.ManagementRequest, headers http.Header) pluginapi.ManagementResponse {
	response := func(status int, result resetActionResult) pluginapi.ManagementResponse {
		body, _ := json.Marshal(result)
		headers.Set("Content-Type", "application/json")
		return pluginapi.ManagementResponse{StatusCode: status, Headers: headers, Body: body}
	}
	e := p.active.Load()
	if e == nil || e.resetProvider == nil {
		return response(503, resetActionResult{Code: "reset_credits_unavailable"})
	}
	switch req.Method {
	case http.MethodGet:
		index := req.Query.Get("auth_index")
		observedAt, err := strconv.ParseInt(req.Query.Get("observed_at"), 10, 64)
		if index == "" || len(index) > 256 || safeLabel(index) != index || err != nil || observedAt <= 0 {
			return response(400, resetActionResult{Code: "invalid_request"})
		}
		return response(e.checkReset(e.resetCtx, index, observedAt))
	case http.MethodPost:
		var input struct {
			Ticket string `json:"ticket"`
		}
		contentType, _, _ := mime.ParseMediaType(req.Headers.Get("Content-Type"))
		if contentType != "application/json" || len(req.Body) > 1024 || json.Unmarshal(req.Body, &input) != nil || len(input.Ticket) != 48 {
			return response(400, resetActionResult{Code: "invalid_request"})
		}
		return response(e.useReset(e.resetCtx, input.Ticket))
	default:
		return response(405, resetActionResult{Code: "invalid_request"})
	}
}
