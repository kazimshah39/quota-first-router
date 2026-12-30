package main

// Claude routing is kept apart from Codex: its own lock, states and worker.
// Warmup, forecasting, learning, startup restrictions, trials and reset
// credits are Codex-only and never see these rows.
//
// Lock order:
//
//	claudePool.priority.writer -> claudePool.mu -> observation.mu, routingArchive.mu
//
// claudePool.mu and engine.mu are never held together. No host call, disk write
// or network request happens while claudePool.mu is held, and a pick only reads
// cached state.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const claudeProvider = "claude"

const (
	claudePollInterval = 5 * time.Minute
	claudeReadingTTL   = 15 * time.Minute
	claudeResetDelay   = 5 * time.Second
	claudeResetSame    = time.Minute
	claudeModelLimit   = 32
	claudeSeenLimit    = 8
)

// Claude reason codes, shared with the monitor.
const (
	claudeReasonWeekly    = "claude_weekly_reset"
	claudeReasonManual    = "manual_priority"
	claudeReasonOnly      = "claude_only"
	claudeReasonUnknown   = "quota_unknown_delegate"
	claudeReasonExhausted = "claude_all_exhausted"
	claudeReasonPin       = "caller_pin"
)

type claudeWindow struct {
	known bool
	claudeSample
	at       time.Time // latest reading accepted for this window
	headerAt time.Time // latest header update
}

// merge applies one reading and reports whether it was accepted. A later reset
// wins. Within one window, replies finish out of order, so usage can only rise,
// unless a poll started after the last header update.
func (w *claudeWindow) merge(n claudeSample, now time.Time, poll bool, started time.Time) bool {
	old := *w
	active := old.known && (old.reset.IsZero() || old.reset.After(now))
	replace := !active || poll && started.After(old.headerAt)
	if active && !n.reset.IsZero() && !old.reset.IsZero() {
		if n.reset.After(old.reset.Add(claudeResetSame)) {
			replace = true
		} else if n.reset.Before(old.reset.Add(-claudeResetSame)) {
			return false
		}
	}
	if !replace {
		n.used = max(n.used, old.used)
		n.rejected = n.rejected || old.rejected
		if n.reset.IsZero() || !old.reset.IsZero() && old.reset.After(n.reset) {
			n.reset = old.reset
		}
	}
	w.known, w.claudeSample, w.at = true, n, now
	if !poll {
		w.headerAt = now
	}
	return true
}

func (w claudeWindow) usedUp() bool { return w.rejected || w.used >= 100 }

// A usable reading counts for 15 minutes, a used-up one until its reset.
func (w claudeWindow) state(now time.Time) string {
	switch {
	case !w.known:
		return "unknown"
	case !w.reset.IsZero() && !w.reset.After(now):
		return "reset_pending_refresh"
	case w.usedUp() && !w.reset.IsZero():
		return "exhausted"
	case now.Sub(w.at) >= claudeReadingTTL:
		return "stale"
	case w.usedUp():
		return "exhausted"
	default:
		return "ready"
	}
}

type claudeAccount struct {
	index, stamp, identity, member, email, plan string
	foreign                                     bool // custom base_url: not a subscription we can read
	generation                                  uint64
	since                                       time.Time // ignore replies to requests older than this login
	five, weekly                                claudeWindow
	models                                      map[string]claudeWindow // family or requested model
	readAt                                      time.Time
	lastError                                   string
	failures                                    int
	nextRefresh                                 time.Time
	priorityKey                                 string
}

func claudeModelKey(model string) string {
	model = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), claudeProvider+"/")
	if i := strings.IndexByte(model, '('); i >= 0 {
		model = model[:i]
	}
	if len(model) > 128 {
		return ""
	}
	return model
}

func claudeModelMatches(key, model string) bool {
	return key == model || slices.Contains(claudeFamilies[:], key) && strings.Contains(model, key)
}

func (a *claudeAccount) availability(model string, now time.Time) string {
	five, weekly := a.five.state(now), a.weekly.state(now)
	if five == "exhausted" || weekly == "exhausted" {
		return "exhausted"
	}
	for key, w := range a.models {
		if claudeModelMatches(key, model) && w.state(now) == "exhausted" {
			return "exhausted"
		}
	}
	for _, state := range []string{"reset_pending_refresh", "unknown", "stale"} {
		if five == state || weekly == state {
			return state
		}
	}
	return "ready"
}

type claudePool struct {
	host         authHost
	fetcher      claudeFetcher
	cfg          config
	now          func() time.Time
	observations *observation
	archive      *routingArchive
	failed       atomic.Bool
	wake         chan struct{}

	mu         sync.Mutex
	accounts   map[string]*claudeAccount
	listed     bool
	listErr    string
	generation uint64
	seenModels []string
	last       map[string]lastRoute
	failures   map[string]lastRoute
	executions localUsage // duplicate detection only

	priority claudePriority
}

func newClaudePool(host authHost, cfg config, now func() time.Time, observations *observation, archive *routingArchive) *claudePool {
	return &claudePool{host: host, cfg: cfg, now: now, observations: observations, archive: archive,
		wake: make(chan struct{}, 1), accounts: map[string]*claudeAccount{}}
}

// A Claude fault must leave Codex routing alone: mark only Claude failed and
// leave Claude picks to CPA. Use only as a deferred call.
func (c *claudePool) recoverFailure() {
	if recover() != nil && c.failed.CompareAndSwap(false, true) {
		c.observations.incident(claudeProvider, "", "worker", "worker_failed", c.now())
	}
}

func (c *claudePool) run(ctx context.Context) {
	defer c.recoverFailure()
	for ctx.Err() == nil && !c.failed.Load() {
		c.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.nextWakeDelay()):
		case <-c.wake:
		}
	}
}

// locked runs f under mu. The deferred unlock keeps a recovered panic from
// leaving the pool locked for the monitor and later replies.
func (c *claudePool) locked(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f()
}

func (c *claudePool) nextWakeDelay() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	now, delay := c.now(), reconcileInterval
	if c.listErr != "" {
		return delay
	}
	for _, a := range c.accounts {
		delay = min(delay, a.nextRefresh.Sub(now))
	}
	return max(0, delay)
}

func (c *claudePool) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *claudePool) readCredential(index string) (claudeCredential, error) {
	raw, err := c.host.Get(index)
	if err != nil {
		return claudeCredential{}, errors.New("credential_read_failed")
	}
	var cred claudeCredential
	if json.Unmarshal(raw, &cred) != nil {
		return claudeCredential{}, errors.New("credential_decode_failed")
	}
	if strings.TrimSpace(cred.Type) == "" {
		cred.Type = claudeProvider
	}
	if cred.ProxyURL == "" {
		cred.ProxyURL = c.cfg.ProxyURL
	}
	return cred, nil
}

// adoptLocked keeps the reading across a token refresh of the same account and
// discards it when the login behind an ID changes.
func (c *claudePool) adoptLocked(id, index, stamp, email string, cred claudeCredential, now time.Time) *claudeAccount {
	a := c.accounts[id]
	if a == nil || a.index != index || a.identity != cred.identity() {
		c.generation++
		next := &claudeAccount{index: index, identity: cred.identity(), generation: c.generation}
		if a != nil && a.identity == "" {
			next.lastError = a.lastError // so the recovery is reported
		}
		if c.listed {
			next.since = now
		}
		a = next
		c.accounts[id] = a
	} else if a.stamp != stamp && a.lastError != "" && a.lastError != "quota_http_429" {
		// A rewritten file is usually a fresh token: check again now, but never
		// cut short a wait the provider asked for.
		a.nextRefresh, a.failures = time.Time{}, 0
	}
	a.stamp, a.member, a.plan, a.foreign = stamp, cred.member(), claudePlan(cred.OrganizationType), cred.BaseURL != ""
	a.email = monitorEmail(email)
	if a.email == "" {
		a.email = monitorEmail(cred.Email)
	}
	return a
}

func (c *claudePool) refresh(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	entries, err := c.host.List()
	now := c.now()
	if err != nil {
		c.locked(func() { c.listErr = "credential_list_failed" })
		c.observations.incident(claudeProvider, "", "roster", "credential_list_failed", now)
		return
	}
	type login struct {
		entry pluginapi.HostAuthFileEntry
		stamp string
		cred  claudeCredential
		err   error
		read  bool
	}
	logins := map[string]*login{}
	disabled := map[string]bool{}
	for _, entry := range entries {
		provider := entry.Provider
		if provider == "" {
			provider = entry.Type
		}
		if !strings.EqualFold(strings.TrimSpace(provider), claudeProvider) || entry.ID == "" {
			continue
		}
		if entry.Disabled || entry.Status == "disabled" {
			disabled[entry.ID] = true
			continue
		}
		if entry.RuntimeOnly || entry.AuthIndex == "" {
			continue
		}
		stamp := fmt.Sprintf("%q:%q:%q:%d:%d", entry.Path, entry.Account, entry.Email, entry.Size, entry.ModTime.UnixNano())
		logins[entry.ID] = &login{entry: entry, stamp: stamp}
	}
	c.locked(func() {
		for id, l := range logins {
			a := c.accounts[id]
			l.read = a == nil || a.index != l.entry.AuthIndex || a.stamp != l.stamp
		}
	})
	for _, l := range logins {
		if l.read {
			l.cred, l.err = c.readCredential(l.entry.AuthIndex)
		}
	}
	previousError := ""
	c.locked(func() {
		previousError, c.listErr = c.listErr, ""
		for id, l := range logins {
			switch {
			case !l.read:
			case l.err != nil:
				// Unverified: drop the reading, and read the file again next time.
				c.generation++
				c.accounts[id] = &claudeAccount{index: l.entry.AuthIndex, email: monitorEmail(l.entry.Email), generation: c.generation,
					since: now, lastError: l.err.Error(), nextRefresh: now.Add(claudePollInterval)}
				c.observations.incident(claudeProvider, id, "quota", l.err.Error(), now)
			default:
				c.adoptLocked(id, l.entry.AuthIndex, l.stamp, l.entry.Email, l.cred, now)
			}
		}
		for id := range c.accounts {
			if logins[id] == nil {
				delete(c.accounts, id)
			}
		}
		c.listed = true
	})
	if previousError != "" {
		c.observations.incident(claudeProvider, "", "roster", "recovered", now)
	}
	c.reconcilePriority(disabled)
	ids := make([]string, 0, len(logins))
	for id := range logins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		c.poll(ctx, id)
		c.reconcilePriority(nil)
	}
}

// poll reads one login if it is due. Logins are polled one at a time.
func (c *claudePool) poll(ctx context.Context, id string) {
	var due bool
	var login claudeAccount
	c.locked(func() {
		if a := c.accounts[id]; a != nil && !c.now().Before(a.nextRefresh) {
			due, login = true, *a
		}
	})
	if !due {
		return
	}
	generation := login.generation
	cred, err := c.readCredential(login.index)
	if err == nil && cred.identity() != login.identity {
		c.locked(func() {
			if a := c.accounts[id]; a != nil && a.generation == generation {
				generation = c.adoptLocked(id, login.index, login.stamp, login.email, cred, c.now()).generation
			}
		})
	}
	started := c.now()
	var reading claudeReading
	if err == nil {
		var body []byte
		requestCtx, cancel := context.WithTimeout(ctx, c.cfg.RequestTimeout)
		body, err = c.fetcher.Fetch(requestCtx, cred)
		cancel()
		if err == nil {
			reading, err = parseClaudeUsage(body, c.now())
		}
	}
	if ctx.Err() != nil {
		return
	}
	now := c.now()
	c.locked(func() {
		a := c.accounts[id]
		if a == nil || a.generation != generation {
			return
		}
		if err != nil {
			c.failedPollLocked(id, a, err, now)
			return
		}
		if a.lastError != "" {
			c.observations.incident(claudeProvider, id, "quota", "recovered", now)
		}
		a.lastError, a.failures = "", 0
		c.applyLocked(id, a, reading, now, true, started)
		a.nextRefresh = a.refreshAfter(now, now.Add(claudePollInterval))
	})
}

// Back off from 5 minutes up to an hour, and longer only if asked to.
func (c *claudePool) failedPollLocked(id string, a *claudeAccount, err error, now time.Time) {
	a.failures++
	a.lastError = "quota_refresh_failed"
	delay := min(time.Hour, claudePollInterval*time.Duration(1<<min(a.failures-1, 4)))
	var qerr *quotaError
	if errors.As(err, &qerr) {
		a.lastError = qerr.code
		delay = max(delay, qerr.retryAfter)
	} else {
		switch code := err.Error(); code {
		case "custom_base_url_unsupported", "invalid_proxy_url", "credential_read_failed", "ineligible_credential":
			a.lastError = code
		}
	}
	a.nextRefresh = now.Add(delay)
	c.observations.incident(claudeProvider, id, "quota", a.lastError, now)
}

// refreshAfter pulls a poll forward to just after the next known reset.
func (a *claudeAccount) refreshAfter(now, next time.Time) time.Time {
	check := func(w claudeWindow) {
		if at := w.reset.Add(claudeResetDelay); w.known && w.reset.After(now) && at.Before(next) {
			next = at
		}
	}
	check(a.five)
	check(a.weekly)
	for _, w := range a.models {
		check(w)
	}
	return next
}

func (c *claudePool) applyLocked(id string, a *claudeAccount, r claudeReading, now time.Time, poll bool, started time.Time) {
	before := a.five
	accepted := false
	apply := func(w *claudeWindow, s *claudeSample, name string) {
		if s == nil {
			return
		}
		old := *w
		if w.merge(*s, now, poll, started) {
			accepted = true
			c.recordResetLocked(id, a, name, old, *w, now)
		}
	}
	apply(&a.five, r.five, "5h")
	apply(&a.weekly, r.weekly, "weekly")
	if poll {
		for _, family := range claudeFamilies {
			if s, ok := r.families[family]; ok {
				a.setModel(family, s, now, true, started)
			} else {
				delete(a.models, family)
			}
		}
	}
	if accepted {
		a.readAt = now
	}
	// A model limit is over once its reset passes; nothing else reports it.
	for key, w := range a.models {
		if w.state(now) == "reset_pending_refresh" {
			delete(a.models, key)
		}
	}
	switch {
	case a.availability("", now) != "ready":
		a.priorityKey = ""
	case a.priorityKey == "" || !before.reset.IsZero() && !warmupClose(a.five.reset.Sub(before.reset), claudeResetSame):
		// The key names one allowance. A timer starting does not end it.
		a.priorityKey = rand.Text()
	}
}

func (a *claudeAccount) setModel(key string, s claudeSample, now time.Time, poll bool, started time.Time) {
	if a.models == nil {
		a.models = map[string]claudeWindow{}
	}
	w, exists := a.models[key]
	if !exists && len(a.models) >= claudeModelLimit {
		for name, old := range a.models {
			if old.state(now) != "exhausted" {
				delete(a.models, name)
			}
		}
		if len(a.models) >= claudeModelLimit {
			return
		}
	}
	w.merge(s, now, poll, started)
	a.models[key] = w
}

// handleUsage applies the rate-limit headers of any Claude reply, including
// failures and token counts, and records real executions.
func (c *claudePool) handleUsage(r pluginapi.UsageRecord) {
	if c == nil || c.failed.Load() {
		return
	}
	defer c.recoverFailure()
	now := c.now()
	reading, blocked := parseClaudeHeaders(r.ResponseHeaders, now)
	wake := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		a := c.accounts[r.AuthID]
		if a != nil && r.AuthIndex != "" && r.AuthIndex != a.index {
			a = nil
		}
		wake := false
		// A reply to a request sent before this login replaced another one
		// may carry the previous account's quota.
		if a != nil && !a.foreign && !r.RequestedAt.Before(a.since) && (reading.five != nil || reading.weekly != nil || len(blocked) > 0) {
			c.applyLocked(r.AuthID, a, reading, now, false, time.Time{})
			for _, s := range blocked {
				for _, model := range []string{claudeModelKey(r.Model), claudeModelKey(r.Alias)} {
					if model != "" {
						a.setModel(model, s, now, false, time.Time{})
						a.readAt = now
					}
				}
			}
			if a.failures == 0 {
				if next := a.refreshAfter(now, a.nextRefresh); next.Before(a.nextRefresh) {
					a.nextRefresh, wake = next, true
				}
			}
		}
		if r.Generate && !c.executions.duplicate(r.RequestID) {
			c.recordExecutionLocked(r, a, now)
		}
		return wake
	}()
	c.reconcilePriority(nil)
	if wake {
		c.signal()
	}
}

// ref is the opaque history name of a login.
func (c *claudePool) ref(id, index string, a *claudeAccount) string {
	if id == "" {
		return ""
	}
	if a == nil || a.member == "" {
		if a != nil {
			index = a.index
		}
		return accountFingerprint(claudeProvider + "\x00" + id + "\x00" + index)
	}
	sum := sha256.Sum256([]byte("qfr-history-claude\x00" + a.member + "\x00" + id))
	return hex.EncodeToString(sum[:8])
}

func (c *claudePool) recordResetLocked(id string, a *claudeAccount, window string, old, next claudeWindow, now time.Time) {
	if !old.known || old.reset.IsZero() || old.reset.After(now) || old.used <= 0 || now.Sub(old.at) > claudeReadingTTL ||
		!next.reset.IsZero() && !next.reset.After(old.reset.Add(claudeResetSame)) {
		return
	}
	left, sampled, end := 100-old.used, old.at, old.reset
	c.archive.add(routeEvent{Provider: claudeProvider, Kind: "reset", At: now, Account: c.ref(id, a.index, a), Window: window, Left: &left, SampledAt: &sampled, ResetAt: &end})
}

func (c *claudePool) recordExecutionLocked(r pluginapi.UsageRecord, a *claudeAccount, now time.Time) {
	x := routeEvent{Provider: claudeProvider, Kind: "execution", At: now, Model: historyModel(claudeModelKey(r.Model)),
		Account: c.ref(r.AuthID, r.AuthIndex, a), Failed: r.Failed, Trace: eventRef(r.TraceID, true), Selection: eventRef(r.SelectionID, false)}
	if r.Failed {
		if status := r.Failure.StatusCode; status >= 400 && status <= 599 {
			x.Status = status
		}
		if x.Trace != "" {
			if c.failures == nil || len(c.failures) >= 4096 {
				c.failures = map[string]lastRoute{}
			}
			c.failures[x.Trace] = lastRoute{ref: x.Account, until: now.Add(10 * time.Minute)}
		}
	} else {
		// Claude reports uncached input, cache reads and cache writes separately.
		// CachedTokens can fall back to cache writes, so only use CacheReadTokens.
		x.Cached = max(0, r.Detail.CacheReadTokens)
		x.Input = max(0, r.Detail.InputTokens)
		for _, n := range []int64{x.Cached, max(0, r.Detail.CacheCreationTokens)} {
			if n > math.MaxInt64-x.Input {
				x.Input = math.MaxInt64
			} else {
				x.Input += n
			}
		}
		x.Output = max(0, r.Detail.OutputTokens)
		if failure, ok := c.failures[x.Trace]; ok {
			x.Failover = failure.ref != x.Account && now.Before(failure.until)
			if x.Failover {
				x.From = failure.ref
			}
			delete(c.failures, x.Trace)
		}
	}
	c.archive.add(x)
}

type claudeRanked struct {
	id           string
	priority     int
	five, weekly claudeWindow
}

// An unknown reset sorts after every known one.
func compareReset(a, b time.Time) int {
	switch {
	case a.Equal(b):
		return 0
	case a.IsZero():
		return 1
	case b.IsZero():
		return -1
	}
	return a.Compare(b)
}

func (x claudeRanked) evidence() pickEvidence {
	e := pickEvidence{ID: x.id}
	five, weekly := 100-x.five.used, 100-x.weekly.used
	e.FiveLeft, e.WeeklyLeft = &five, &weekly
	if !x.weekly.reset.IsZero() {
		reset := x.weekly.reset
		e.Reset = &reset
	}
	return e
}

// chooseLocked never rejects a request and never excludes every offered login:
// Claude must not become less available than without the plugin.
func (c *claudePool) chooseLocked(req pluginapi.SchedulerPickRequest, now time.Time) decision {
	d := decision{}
	model := claudeModelKey(req.Model)
	pinned, _ := req.Options.Metadata["pinned_auth_id"].(string)
	candidates := append([]pluginapi.SchedulerAuthCandidate(nil), req.Candidates...)
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	var usable []claudeRanked
	var usedUp []string
	unknown := false
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if seen[candidate.ID] {
			continue
		}
		seen[candidate.ID] = true
		note := candidateNote{ID: candidate.ID, Priority: candidate.Priority, Reason: "unknown"}
		if a := c.accounts[candidate.ID]; a != nil && candidate.ID != "" {
			note.Reason = a.availability(model, now)
			if a.five.known && !a.five.reset.IsZero() {
				reset := a.five.reset
				note.Reset = &reset
			}
			if a.weekly.known && !a.weekly.reset.IsZero() {
				reset := a.weekly.reset
				note.WeeklyReset = &reset
			}
			if note.Reason == "ready" {
				usable = append(usable, claudeRanked{candidate.ID, candidate.Priority, a.five, a.weekly})
			}
		}
		switch note.Reason {
		case "ready":
		case "exhausted":
			usedUp = append(usedUp, candidate.ID)
		default:
			unknown = true
		}
		d.Candidates = append(d.Candidates, note)
	}
	sort.SliceStable(usable, func(i, j int) bool {
		if n := compareReset(usable[i].weekly.reset, usable[j].weekly.reset); n != 0 {
			return n < 0
		}
		return compareReset(usable[i].five.reset, usable[j].five.reset) < 0
	})
	if pinned != "" {
		d.Reason = claudeReasonPin
		return d
	}
	if len(usable) == 0 {
		if unknown || len(usedUp) == 0 {
			d.Reason, d.Excluded = claudeReasonUnknown, usedUp
		} else {
			d.Reason = claudeReasonExhausted
		}
		return d
	}
	chosen := 0
	d.Reason = claudeReasonWeekly
	if len(usable) == 1 {
		d.Reason = claudeReasonOnly
	}
	if preferred := c.preferredLocked(model, now); preferred != "" {
		if i := slices.IndexFunc(usable, func(x claudeRanked) bool { return x.id == preferred }); i >= 0 {
			chosen, d.Reason = i, claudeReasonManual
		}
	}
	x := usable[chosen]
	d.AuthID, d.Priority = x.id, x.priority
	if !x.five.reset.IsZero() {
		d.Reset = &x.five.reset
	}
	if !x.weekly.reset.IsZero() {
		d.WeeklyReset = &x.weekly.reset
	}
	d.Comparison = &comparison{Selected: x.evidence(), Basis: claudeReasonWeekly}
	for i := range usable {
		if i != chosen {
			alternative := usable[i].evidence()
			d.Comparison.Alternative = &alternative
			break
		}
	}
	return d
}

// pick reports false when Claude routing has failed and CPA should carry on
// untouched.
func (c *claudePool) pick(req pluginapi.SchedulerPickRequest) (d decision, now time.Time, ok bool) {
	if c == nil || c.failed.Load() {
		return decision{}, time.Time{}, false
	}
	defer c.recoverFailure()
	c.mu.Lock()
	defer c.mu.Unlock()
	now = c.now()
	c.rememberModelLocked(req.Model)
	d = c.chooseLocked(req, now)
	c.recordPickLocked(req, d, now)
	return d, now, true
}

// The monitor looks model limits up by the names requests actually used.
func (c *claudePool) rememberModelLocked(model string) {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), claudeProvider+"/")
	if name == "" || len(name) > 128 || safeLabel(name) != name || slices.Contains(c.seenModels, name) {
		return
	}
	if len(c.seenModels) >= claudeSeenLimit {
		c.seenModels = c.seenModels[1:]
	}
	c.seenModels = append(c.seenModels, name)
}

func (c *claudePool) recordPickLocked(req pluginapi.SchedulerPickRequest, d decision, now time.Time) {
	model := claudeModelKey(req.Model)
	trace, _ := req.Options.Metadata["trace_id"].(string)
	selection, _ := req.Options.Metadata[pluginapi.SelectionIDMetadataKey].(string)
	pinned, _ := req.Options.Metadata["pinned_auth_id"].(string)
	x := routeEvent{Provider: claudeProvider, Kind: "no_pick", At: now, Model: historyModel(model), Reason: d.Reason, Trace: eventRef(trace, true), Selection: eventRef(selection, false)}
	notes := map[string]string{}
	for _, note := range d.Candidates {
		notes[note.ID] = historyCandidateReason(note.Reason)
		switch note.Reason {
		case "ready":
			x.Eligible++
		case "exhausted":
			x.Exhausted++
		default:
			x.Unknown++
		}
	}
	ids := make([]string, 0, len(c.accounts))
	for id := range c.accounts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	x.Candidates = []historyCandidate{}
	for _, id := range ids {
		if len(x.Candidates) == historyCandidateLimit {
			x.CandidatesTruncated = true
			break
		}
		reason, offered := notes[id]
		if pinned != "" && pinned != id {
			reason = "pinned_elsewhere"
		} else if !offered {
			reason = "not_offered"
		}
		x.Candidates = append(x.Candidates, historyCandidate{Account: c.ref(id, "", c.accounts[id]), Reason: reason})
	}
	for id := range notes {
		if c.accounts[id] == nil {
			x.CandidatesTruncated = true
		}
	}
	if d.AuthID != "" && d.Comparison != nil {
		v := d.Comparison.Selected
		x.Kind = "pick"
		x.Account = c.ref(d.AuthID, "", c.accounts[d.AuthID])
		x.FiveLeft, x.WeeklyLeft, x.ResetAt = v.FiveLeft, v.WeeklyLeft, v.Reset
		if alternative := d.Comparison.Alternative; alternative != nil {
			x.Alternative = c.ref(alternative.ID, "", c.accounts[alternative.ID])
		}
		last := c.last[model]
		if last.ref != "" && last.ref != x.Account {
			x.From = last.ref
			previous, offered := notes[last.id]
			switch {
			case d.Reason == claudeReasonManual:
				x.Cause = "manual"
			case !offered:
				x.Cause = "not_offered"
			case previous == "ready":
				x.Cause = claudeReasonWeekly
			default:
				x.Cause = previous
			}
		}
		if model != "" {
			if c.last == nil || len(c.last) >= 256 && last.ref == "" {
				c.last = map[string]lastRoute{}
			}
			c.last[model] = lastRoute{id: d.AuthID, ref: x.Account}
		}
	}
	c.archive.add(x)
}

type claudeView struct {
	rows     []monitorAccount
	problem  bool
	priority *priorityView
}

func (w claudeWindow) quota() quotaWindow {
	if !w.known {
		return quotaWindow{}
	}
	used := w.used
	if w.rejected {
		used = 100
	}
	q := quotaWindow{Utilization: &used}
	if !w.reset.IsZero() {
		reset := w.reset
		q.ResetsAt = &reset
	}
	return q
}

func (c *claudePool) view(now time.Time) (v claudeView) {
	if c == nil {
		return v
	}
	defer func() {
		v.problem = v.problem || c.failed.Load()
	}()
	defer c.recoverFailure()
	c.mu.Lock()
	defer c.mu.Unlock()
	v.problem = c.listErr != ""
	if !c.failed.Load() {
		v.priority = c.priorityViewLocked(now)
	}
	ids := make([]string, 0, len(c.accounts))
	members := map[string]int{}
	for id, a := range c.accounts {
		ids = append(ids, id)
		members[a.member]++
	}
	sort.Strings(ids)
	for _, id := range ids {
		a := c.accounts[id]
		row := monitorAccount{Provider: claudeProvider, ID: safeLabel(id), Index: safeLabel(a.index), Email: a.email,
			Error: a.lastError, Failures: a.failures, NextRefresh: a.nextRefresh, Availability: "unknown"}
		if !a.readAt.IsZero() {
			row.Availability = a.availability("", now)
			q := &quotaSnapshot{Provider: claudeProvider, PlanType: a.plan, ReadAt: a.readAt, Weekly: a.weekly.quota(), Models: map[string][]quotaWindow{}}
			if a.five.known {
				five := a.five.quota()
				q.FiveHour = &five
			}
			// Expired or aged-out model limits no longer block anything.
			current := map[string]quotaWindow{}
			for key, w := range a.models {
				if state := w.state(now); state == "ready" || state == "exhausted" {
					current[key] = w.quota()
					q.Models[safeLabel(key)] = []quotaWindow{w.quota()}
				}
			}
			for _, name := range c.seenModels {
				var windows []quotaWindow
				for key, window := range current {
					if claudeModelMatches(key, claudeModelKey(name)) {
						windows = append(windows, window)
					}
				}
				if len(windows) > 0 {
					q.Models[name] = windows
				}
			}
			row.Quota = q
			row.FiveHourIdle = a.five.state(now) == "ready" && a.five.reset.IsZero()
		}
		if v.priority != nil && a.member != "" && members[a.member] == 1 && a.availability("", now) == "ready" {
			row.PriorityKey = a.priorityKey
		}
		v.rows = append(v.rows, row)
	}
	return v
}

// accountNames maps history references back to the current logins.
func (c *claudePool) accountNames(names map[string]string) {
	if c == nil {
		return
	}
	defer c.recoverFailure()
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, a := range c.accounts {
		if len(names) >= monitorAccountLimit {
			return
		}
		names[c.ref(id, "", a)] = safeLabel(id)
	}
}
