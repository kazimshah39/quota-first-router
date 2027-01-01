package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const reconcileInterval = 30 * time.Second

type authHost interface {
	List() ([]pluginapi.HostAuthFileEntry, error)
	Get(string) (json.RawMessage, error)
}

type accountState struct {
	learning           memberLearning
	Index              string         `json:"auth_index"`
	Provider           string         `json:"provider"`
	Stamp              string         `json:"-"`
	Email              string         `json:"-"`
	Priority           *int           `json:"-"`
	Snapshot           *quotaSnapshot `json:"quota,omitempty"`
	LastError          string         `json:"last_error,omitempty"`
	NextRefresh        time.Time      `json:"next_refresh"`
	Failures           int            `json:"consecutive_failures"`
	unauthorizedStreak int
	resetRefresh       uint64
	resetConfirmation  *resetConfirmation
	earlyRefill        earlyRefillWatch

	priorityKey         string
	routingConfirmed    bool
	RoutingStatus       string            `json:"routing_status,omitempty"`
	RoutingUntil        time.Time         `json:"-"`
	WarmupWindow        warmupWindowState `json:"-"`
	WarmupCycle         time.Time         `json:"-"`
	WarmupFirstReady    time.Time         `json:"-"`
	WarmupHandled       time.Time         `json:"-"`
	WarmupRetryAt       time.Time         `json:"-"`
	WarmupSentAt        time.Time         `json:"-"`
	WarmupConfirmEnd    time.Time         `json:"-"`
	WarmupConfirmRead   time.Time         `json:"-"`
	WarmupStatus        string            `json:"-"`
	WarmupCooldown      time.Time         `json:"-"`
	warmupCheckFailures int
}

type engine struct {
	startup        startupRestrictions
	archive        routingArchive
	routes         routeMemory
	affinity       affinityMemory
	usage          localUsage
	deliveries     deliveryMemory
	recovery       map[routeKey]capacityRecovery
	plans          map[string]projection
	profiles       map[string]*memberProfile
	dirtyProfiles  bool
	savedProfiles  time.Time
	host           authHost
	fetcher        quotaFetcher
	cfg            config
	now            func() time.Time
	mu             sync.RWMutex
	states         map[string]accountState
	listErr        string
	last           decision
	picks          atomic.Uint64
	routed         atomic.Uint64
	failed         atomic.Bool
	refresh        sync.Mutex
	observations   *observation
	warmup         *warmupWorker
	warmupError    string
	warmupInFlight string // exact member of the single outbound probe, under mu
	resetProvider  *resetProvider
	resetCPA       *warmupCPA
	resetCtx       context.Context
	resetTickets   map[string]resetTicket
	resetBusy      map[string]bool
	resetSlots     chan struct{}
	quotaWake      chan struct{}
	manual         manualPriority
	claude         *claudePool
}

func newEngine(host authHost, fetcher quotaFetcher, cfg config) *engine {
	e := &engine{host: host, fetcher: fetcher, cfg: cfg, now: time.Now, states: make(map[string]accountState), observations: newObservation(time.Now()),
		resetTickets: make(map[string]resetTicket), resetBusy: make(map[string]bool), resetSlots: make(chan struct{}, 4), quotaWake: make(chan struct{}, 1)}
	e.claude = newClaudePool(host, cfg, func() time.Time { return e.now() }, e.observations, &e.archive)
	return e
}

func (e *engine) run(ctx context.Context) {
	defer e.saveProfiles()
	defer e.saveRestrictions()
	for ctx.Err() == nil {
		e.refreshQuota(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(e.nextWakeDelay()):
		case <-e.quotaWake:
		}
	}
}

// Check the roster at least every 30s while idle, but don't round a quota
// deadline up to the next roster check. Explicit refreshes can wake us sooner.
func (e *engine) nextWakeDelay() time.Duration {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.listErr != "" {
		// An overdue account cannot be polled until the roster is available.
		return reconcileInterval
	}
	now, delay := e.now(), reconcileInterval
	for _, s := range e.states {
		delay = min(delay, s.NextRefresh.Sub(now))
	}
	return max(0, delay)
}

func (s *accountState) updateRosterRouting(entry pluginapi.HostAuthFileEntry, now time.Time) {
	// CPA can keep an unexpired token active after renewal fails. Only a
	// routing observation (or replacing this credential) can lift sign_in.
	if s.RoutingStatus == "sign_in" {
		return
	}
	// A trial is only meaningful while the original hold is still visible.
	if entry.Unavailable && entry.NextRetryAfter.After(now) {
		if !entry.NextRetryAfter.Equal(s.RoutingUntil) || s.RoutingStatus == "" {
			s.RoutingStatus = "cooldown"
			s.RoutingUntil = entry.NextRetryAfter
		}
	} else if !entry.Unavailable && entry.Status == "active" {
		s.RoutingStatus = ""
		s.RoutingUntil = time.Time{}
	}
}

func (e *engine) refreshQuota(ctx context.Context) {
	e.refresh.Lock()
	defer e.refresh.Unlock()
	if ctx.Err() != nil {
		return
	}
	entries, err := e.host.List()
	if err != nil {
		e.mu.Lock()
		e.listErr = "credential_list_failed"
		e.plans = nil
		for id, s := range e.states {
			s.learning = memberLearning{}
			s.earlyRefill.breakPairs()
			e.states[id] = s
		}
		e.mu.Unlock()
		e.observations.incident("codex", "", "roster", "credential_list_failed", e.now())
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	eligible := make(map[string]bool)
	e.mu.Lock()
	previousListError := e.listErr
	e.listErr = ""
	for _, entry := range entries {
		provider := entry.Provider
		if provider == "" {
			provider = entry.Type
		}
		provider = strings.ToLower(strings.TrimSpace(provider))
		if provider != "codex" || entry.Disabled || entry.Status == "disabled" || entry.RuntimeOnly || entry.ID == "" || entry.AuthIndex == "" {
			continue
		}
		eligible[entry.ID] = true
		state := e.states[entry.ID]
		stamp := fmt.Sprintf("%q:%q:%q:%d:%d", entry.Path, entry.Account, entry.Email, entry.Size, entry.ModTime.UnixNano())
		if state.Index != entry.AuthIndex || state.Provider != provider {
			if state.Index != "" {
				e.invalidateStartupRestrictionLocked(entry.ID)
			}
			state = accountState{Index: entry.AuthIndex, Provider: provider, Stamp: stamp}
		} else if state.Stamp != stamp {
			e.invalidateStartupRestrictionLocked(entry.ID)
			// A verified request can update the file without changing the
			// account. Invalidate quota immediately, but carry the warmup
			// result provisionally until the refreshed quota confirms identity.
			previous := state
			state = accountState{Index: entry.AuthIndex, Provider: provider, Stamp: stamp, resetRefresh: previous.resetRefresh, earlyRefill: previous.earlyRefill}
			state.earlyRefill.breakPairs()
			if e.warmup != nil {
				state.carryWarmupAcrossCredentialWrite(previous)
			}
		}
		state.updateRosterRouting(entry, e.now())
		if state.RoutingStatus != "" {
			state.priorityKey = ""
		}
		state.Email = monitorEmail(entry.Email)
		priority := entry.Priority
		state.Priority = &priority
		e.states[entry.ID] = state
	}
	for id := range e.states {
		if !eligible[id] {
			e.invalidateStartupRestrictionLocked(id)
			delete(e.states, id)
		}
	}
	e.mu.Unlock()
	e.verifyStartupRestrictions(ctx, entries)
	e.reconcilePriorityRoster(entries)
	if previousListError != "" {
		e.observations.incident("codex", "", "roster", "recovered", e.now())
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if !eligible[entry.ID] {
			continue
		}
		provider := entry.Provider
		if provider == "" {
			provider = entry.Type
		}
		provider = strings.ToLower(strings.TrimSpace(provider))
		e.mu.RLock()
		state := e.states[entry.ID]
		e.mu.RUnlock()
		if e.now().Before(state.NextRefresh) {
			continue
		}
		previousError := state.LastError
		refreshIndex, refreshStamp, resetRefresh := state.Index, state.Stamp, state.resetRefresh
		started := e.now()
		snap, err := e.readQuota(ctx, entry.AuthIndex, provider)
		reply, reported := e.observeRouting(ctx, entry.ID, refreshIndex, started, snap, state.resetConfirmation)
		if ctx.Err() != nil {
			return
		}
		now := e.now()
		e.mu.Lock()
		// The warmup worker may have recorded an outcome during the quota read.
		state = e.states[entry.ID]
		if state.Index != refreshIndex || state.Stamp != refreshStamp || state.resetRefresh != resetRefresh {
			e.mu.Unlock()
			continue
		}
		previous := state
		if err == nil || reply.Status == "sign_in" || e.startupCredentialChangedLocked(entry.ID, snap) {
			e.invalidateStartupRestrictionLocked(entry.ID)
		}
		state.routingConfirmed = reported
		if reported {
			state.RoutingStatus, state.RoutingUntil = reply.Status, reply.Until
		} else if state.RoutingStatus == "trial_ready" || state.RoutingStatus == "trial_running" {
			state.RoutingStatus = "checking"
		}
		if err != nil {
			state.earlyRefill.breakPairs()
			if previous.resetConfirmation != nil || e.resetBusy[state.usageKey()] ||
				state.earlyRefill.member != "" && state.earlyRefill.resetRevision != state.resetRefresh {
				state.earlyRefill.blockAnchors()
			}
			state.WarmupWindow.breakIdleEvidence()
			state.warmupCheckFailures = 0
			state.WarmupFirstReady = time.Time{}
			state.WarmupCycle = time.Time{}
			state.WarmupConfirmEnd, state.WarmupConfirmRead = time.Time{}, time.Time{}
			state.Failures++
			state.unauthorizedStreak = 0
			state.LastError = "quota_refresh_failed"
			for _, code := range []string{"custom_base_url_unsupported", "invalid_proxy_url", "credential_read_failed", "ineligible_credential"} {
				if err.Error() == code {
					state.LastError = code
				}
			}
			var qerr *quotaError
			delay := time.Minute * time.Duration(1<<min(state.Failures-1, 4))
			if errors.As(err, &qerr) {
				state.LastError = qerr.code
				if qerr.code == "quota_http_401" {
					state.unauthorizedStreak = previous.unauthorizedStreak + 1
					// Only slow a confirmed sign-in hold. Credential changes
					// reset this state on the next roster scan.
					if state.unauthorizedStreak >= 5 && state.RoutingStatus == "sign_in" {
						delay = time.Hour
					}
				}
				delay = max(delay, qerr.retryAfter)
				if qerr.code == "quota_http_401" || qerr.code == "quota_http_403" {
					e.invalidateStartupRestrictionLocked(entry.ID)
					state.Snapshot = nil
				}
			}
			state.NextRefresh = now.Add(delay)
			e.observations.incident("codex", entry.ID, "quota", state.LastError, now)
		} else {
			state.Snapshot = &snap
			state.LastError = ""
			state.Failures = 0
			state.unauthorizedStreak = 0
			state.NextRefresh = nextRefresh(snap, now, e.cfg.PollInterval)
			if e.warmup != nil {
				state.observeWarmupWithLedger(snap, now, e.cfg, e.warmup.ledger)
			} else {
				state.WarmupWindow.observe(snap, now, min(e.cfg.MaxAge, 2*time.Minute))
			}
			if previousError != "" {
				e.observations.incident("codex", entry.ID, "quota", "recovered", now)
			}
		}
		e.recordRollover(entry.ID, previous, state, now)
		state.followReset(now, e.cfg.MaxAge)
		e.learn(&state, previous, reply, started)
		var refills [2]earlyRefillEvent
		if err == nil {
			refills = e.observeRefillQuotaLocked(entry.ID, &state, previous, started, now)
			e.usage.prune(now, state.usageKey(), started)
		}
		state.priorityKey = e.nextPriorityKey(previous, state, now)
		e.states[entry.ID] = state
		for i, refill := range refills {
			if refill.before > 0 {
				e.recordEarlyRefillLocked(&state, refillWindows[i], refill.before, refill.after, now)
			}
		}
		e.mu.Unlock()
		e.reconcilePriority(entry.ID)
	}
	e.saveRestrictions()
	e.replan()
	if e.now().Sub(e.savedProfiles) >= 5*time.Minute {
		e.saveProfiles()
	}
	if e.warmup != nil {
		select {
		case e.warmup.wake <- struct{}{}:
		default:
		}
	}
}

func (e *engine) readQuota(ctx context.Context, index, provider string) (quotaSnapshot, error) {
	raw, err := e.host.Get(index)
	if err != nil {
		return quotaSnapshot{}, errors.New("credential_read_failed")
	}
	var cred credential
	if err := json.Unmarshal(raw, &cred); err != nil {
		return quotaSnapshot{}, errors.New("credential_decode_failed")
	}
	if strings.TrimSpace(cred.Type) == "" {
		cred.Type = provider
	}
	if cred.ProxyURL == "" {
		cred.ProxyURL = e.cfg.ProxyURL
	}
	ctx, cancel := context.WithTimeout(ctx, e.cfg.RequestTimeout)
	defer cancel()
	s, err := e.fetcher.Fetch(ctx, cred)
	s.tokenDigest = tokenDigest(cred)
	if err != nil {
		s = quotaSnapshot{warmupAccountKey: cred.warmupMemberKey(), tokenDigest: s.tokenDigest}
	}
	return s, err
}

func nextRefresh(s quotaSnapshot, now time.Time, interval time.Duration) time.Time {
	next := now.Add(interval)
	windows := []*quotaWindow{&s.Weekly, s.FiveHour}
	for i := range s.Windows {
		windows = append(windows, &s.Windows[i])
	}
	for _, ws := range s.Models {
		for i := range ws {
			windows = append(windows, &ws[i])
		}
	}
	for _, w := range windows {
		if w != nil && w.ResetsAt != nil && w.ResetsAt.Add(5*time.Second).Before(next) {
			next = w.ResetsAt.Add(5 * time.Second)
		}
	}
	return maxTime(next, now.Add(reconcileInterval))
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func providerOnly(req pluginapi.SchedulerPickRequest, provider string) bool {
	if req.Provider != provider && !(req.Provider == "" && len(req.Providers) == 1 && req.Providers[0] == provider) {
		return false
	}
	for _, p := range req.Providers {
		if p != provider {
			return false
		}
	}
	for _, c := range req.Candidates {
		if c.Provider != provider {
			return false
		}
	}
	return true
}

func candidateIdentity(c pluginapi.SchedulerAuthCandidate) string {
	accountID, _ := c.Metadata["account_id"].(string)
	account, _ := c.Metadata["account_uuid"].(string)
	org, _ := c.Metadata["organization_uuid"].(string)
	token, _ := c.Metadata["access_token"].(string)
	if accountID == "" && account == "" && token == "" {
		return ""
	}
	return (credential{Type: c.Provider, AccountUUID: account, AccountID: accountID, Organization: org, AccessToken: token}).identity()
}

// A Claude-only pick never touches Codex state. It is never rejected.
func (e *engine) pickClaude(req pluginapi.SchedulerPickRequest) pluginapi.SchedulerPickResponse {
	if e.failed.Load() {
		return pluginapi.SchedulerPickResponse{}
	}
	d, now, ok := e.claude.pick(req)
	if !ok {
		return pluginapi.SchedulerPickResponse{}
	}
	e.observations.recordDecision(claudeProvider, d, req.Model, req.Stream, now)
	e.picks.Add(1)
	if d.AuthID == "" {
		return pluginapi.SchedulerPickResponse{ExcludeCandidates: d.Excluded}
	}
	e.routed.Add(1)
	return pluginapi.SchedulerPickResponse{AuthID: d.AuthID, Handled: true}
}

func (e *engine) pick(req pluginapi.SchedulerPickRequest) pluginapi.SchedulerPickResponse {
	if providerOnly(req, claudeProvider) {
		return e.pickClaude(req)
	}
	e.mu.Lock()
	if e.failed.Load() {
		e.mu.Unlock()
		return pluginapi.SchedulerPickResponse{}
	}
	now := e.now()
	e.usage.pruneIdentities(now, e.states)
	_, typical := e.usage.demand(now)
	model := routeModel(req.Model)
	pending, completed := e.usage.counts(now)
	r := ranking{
		maxAge: e.cfg.MaxAge, strategy: e.cfg.RoutingStrategy, preferred: e.preferredLocked(now), plans: e.plans, pending: pending, completed: completed,
		typical: typical, busy: e.resetBusy, startup: &e.startup, model: model, overloads: e.routes.overloads, previous: e.routes.last[model].id, recovery: e.recovery,
	}
	digest, valid := affinityDigest(model, req)
	if valid {
		r.recent = e.affinity.get(digest, now)
	}
	d := choose(req, e.states, now, r)
	e.updateCapacityRecovery(req, d, now, r)
	provider := ""
	if providerOnly(req, "codex") {
		provider = "codex"
		if valid {
			e.rememberAffinityLocked(d, digest, now)
		}
		e.recordPick(req, d, now)
	}
	e.reserveLocked(req, d, now)
	e.rememberDeliveryLocked(req, d, now)
	e.last = d
	e.mu.Unlock()
	e.observations.recordDecision(provider, d, req.Model, req.Stream, now)
	e.picks.Add(1)
	if d.AuthID == "" {
		// Stop repeated selection passes only for a completely known-empty
		// Codex offer. Unknowns, mixed offers, trials and pins still go to CPA.
		pin, _ := req.Options.Metadata["pinned_auth_id"].(string)
		trial := false
		for _, c := range req.Candidates {
			if c.Attributes["qfr_trial"] == "1" {
				trial = true
				break
			}
		}
		if !trial && pin == "" && len(d.Excluded) > 0 && len(d.Excluded) == len(req.Candidates) && d.Reason == "no_usable_quota" {
			return pluginapi.SchedulerPickResponse{Handled: true, Reject: true, RejectReason: "No usable Codex quota for this model", RejectCode: "auth_unavailable", ExcludeCandidates: d.Excluded}
		}
		return pluginapi.SchedulerPickResponse{ExcludeCandidates: d.Excluded}
	}
	e.routed.Add(1)
	return pluginapi.SchedulerPickResponse{AuthID: d.AuthID, Handled: true}
}

func (e *engine) status() any {
	e.mu.RLock()
	defer e.mu.RUnlock()
	accounts := make(map[string]accountState, len(e.states))
	for id, state := range e.states {
		accounts[id] = state
	}
	return struct {
		Version      string                  `json:"version"`
		Policy       string                  `json:"selection_policy"`
		Usage        usageTotals             `json:"usage"`
		RoutingMode  string                  `json:"routing_mode"`
		Mode         string                  `json:"mode"`
		PollInterval string                  `json:"poll_interval"`
		MaxAge       string                  `json:"max_age"`
		Accounts     map[string]accountState `json:"accounts"`
		ListError    string                  `json:"list_error,omitempty"`
		LastDecision decision                `json:"last_decision"`
		Picks        uint64                  `json:"picks"`
		Routed       uint64                  `json:"routed"`
		WorkerFailed bool                    `json:"worker_failed"`
	}{buildVersion, e.cfg.strategy(), e.usage.totals, e.cfg.strategy(), "active", e.cfg.PollInterval.String(), e.cfg.MaxAge.String(), accounts, e.listErr, e.last, e.picks.Load(), e.routed.Load(), e.failed.Load()}
}
