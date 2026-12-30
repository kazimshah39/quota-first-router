package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const historyPath = "/v0/management/plugins/" + pluginID + "/history"

// Only these fields may reach the private journal. Identifiers from the host,
// request headers, credentials, failure bodies and provider payloads stay out.
type routeEvent struct {
	Sequence            uint64             `json:"sequence"`
	Provider            string             `json:"provider,omitempty"` // empty on older stored events: Codex
	At                  time.Time          `json:"at"`
	Kind                string             `json:"kind"`
	Model               string             `json:"model,omitempty"`
	Account             string             `json:"account,omitempty"`
	From                string             `json:"from,omitempty"`
	Cause               string             `json:"cause,omitempty"`
	Reason              string             `json:"reason,omitempty"`
	FiveLeft            *float64           `json:"five_left,omitempty"`
	WeeklyLeft          *float64           `json:"weekly_left,omitempty"`
	Pending             int                `json:"pending,omitempty"`
	Tight               bool               `json:"tight,omitempty"`
	Eligible            int                `json:"eligible"`
	Exhausted           int                `json:"exhausted,omitempty"`
	Free                int                `json:"free,omitempty"`
	Unknown             int                `json:"unknown,omitempty"`
	Alternative         string             `json:"alternative,omitempty"`
	ResetAt             *time.Time         `json:"reset_at,omitempty"`
	ExhaustionAt        *time.Time         `json:"exhaustion_at,omitempty"`
	Rate                float64            `json:"rate,omitempty"`
	Window              string             `json:"window,omitempty"`
	BeforeUsed          *float64           `json:"before_used,omitempty"`
	AfterUsed           *float64           `json:"after_used,omitempty"`
	RelatedMembers      *int               `json:"related_members,omitempty"`
	MemberRef           string             `json:"member_ref,omitempty"`
	Left                *float64           `json:"left,omitempty"`
	SampledAt           *time.Time         `json:"sampled_at,omitempty"`
	Status              int                `json:"status,omitempty"`
	Failed              bool               `json:"failed,omitempty"`
	Failover            bool               `json:"failover,omitempty"`
	Input               int64              `json:"input_tokens,omitempty"`
	Cached              int64              `json:"cached_tokens,omitempty"`
	Output              int64              `json:"output_tokens,omitempty"`
	Trace               string             `json:"request_ref,omitempty"`
	Selection           string             `json:"selection_ref,omitempty"`
	Outcome             string             `json:"outcome,omitempty"`
	Candidates          []historyCandidate `json:"candidates"`
	CandidatesTruncated bool               `json:"candidates_truncated,omitempty"`
	Demand              *resetDemand       `json:"demand,omitempty"`
}

type routeSummary struct {
	Picks        int   `json:"picks"`
	Switches     int   `json:"switches"`
	NoPicks      int   `json:"no_picks"`
	Failures     int   `json:"failures"`
	Failovers    int   `json:"failovers"`
	Resets       int   `json:"resets"`
	EarlyRefills int   `json:"early_refills"`
	Completed    int   `json:"completed"`
	Input        int64 `json:"input_tokens"`
	Cached       int64 `json:"cached_tokens"`
	Output       int64 `json:"output_tokens"`
}

func (s *routeSummary) add(x *routeEvent) {
	switch x.Kind {
	case "pick":
		s.Picks++
		if x.From != "" {
			s.Switches++
		}
	case "no_pick":
		s.NoPicks++
	case "execution":
		if x.Failed {
			s.Failures++
			return
		}
		s.Completed++
		if x.Failover {
			s.Failovers++
		}
		s.Input += x.Input
		s.Cached += x.Cached
		s.Output += x.Output
	case "reset":
		s.Resets++
	case "early_refill":
		s.EarlyRefills++
	}
}

type historyPage struct {
	Persistent   bool                     `json:"persistent"`
	StorageError bool                     `json:"storage_error"`
	Dropped      uint64                   `json:"dropped"`
	Oldest       *time.Time               `json:"oldest_at,omitempty"`
	Summary      routeSummary             `json:"summary"`
	ByAccount    map[string]*routeSummary `json:"by_account"`
	Accounts     map[string]string        `json:"accounts"`
	Events       []*routeEvent            `json:"events"`
	NextBefore   uint64                   `json:"next_before,omitempty"`
}

// Route memory is independent of the journal. Never restore an account choice,
// a transient preference or an unfinished retry from historical evidence.
type routeKey struct{ member, model string }
type lastRoute struct {
	key, id, ref string
	until        time.Time
}
type routeMemory struct {
	last      map[string]lastRoute
	overloads map[routeKey]time.Time
	failures  map[string]lastRoute
}

func routeModel(model string) string {
	model = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "codex/")
	if len(model) > 128 {
		return ""
	}
	return model
}

// Every suffix is from a fixed vocabulary, so a caller's alias cannot pass.
var publicModel = regexp.MustCompile(`^(` +
	`gpt-[0-9]{1,2}(\.[0-9]{1,2})?o?(-(codex|mini|nano|max|pro|spark|sol|terra|luna|astra|chat|thinking|instant))*|` +
	`o[134](-(mini|pro))?|codex-auto-review|` +
	`claude-(opus|sonnet|haiku|fable)-[0-9]{1,2}(-[0-9]{1,2})?(-[0-9]{8})?(-latest|-thinking)?|` +
	`claude-[0-9](-[0-9])?-(opus|sonnet|haiku)(-[0-9]{8}|-latest)?` +
	`)$`)

func historyModel(model string) string {
	// Only public model names may reach disk, never caller aliases.
	if len(model) <= 64 && publicModel.MatchString(model) {
		return model
	}
	return "other"
}

func accountRef(id string, s accountState) string {
	if id == "" {
		return ""
	}
	if s.Snapshot == nil || !validWarmupKey(s.Snapshot.warmupAccountKey) {
		return accountFingerprint(id + "\x00" + s.Index)
	}
	sum := sha256.Sum256([]byte("qfr-history\x00" + s.Snapshot.warmupAccountKey + "\x00" + id))
	return hex.EncodeToString(sum[:8])
}

func eventRef(id string, short bool) string { return accountFingerprint(routingID(id, short)) }

// Called under engine.mu, in the same order that decisions reserve capacity.
func (e *engine) recordPick(req pluginapi.SchedulerPickRequest, d decision, now time.Time) {
	model := routeModel(req.Model)
	trace, _ := req.Options.Metadata["trace_id"].(string)
	selection, _ := req.Options.Metadata[pluginapi.SelectionIDMetadataKey].(string)
	x := routeEvent{Kind: "no_pick", At: now, Model: historyModel(model), Reason: d.Reason, Trace: eventRef(trace, true), Selection: eventRef(selection, false)}
	x.Candidates, x.CandidatesTruncated = historyCandidates(req, d, e.states)
	last := e.routes.last[model]
	previous := "not_offered"
	for _, c := range d.Candidates {
		if c.ID == last.id {
			previous = c.Reason
		}
		switch c.Reason {
		case "ready":
			x.Eligible++
		case "exhausted":
			x.Exhausted++
		case "free_plan_excluded":
			x.Free++
		default:
			x.Unknown++
		}
	}
	if c := d.Comparison; c != nil {
		s := e.states[d.AuthID]
		v := c.Selected
		x.Kind = "pick"
		x.Reason = c.Basis
		switch d.Reason {
		case "smart_recovery":
			x.Reason = d.Reason
		}
		x.Account = accountRef(d.AuthID, s)
		x.FiveLeft, x.WeeklyLeft, x.Pending, x.Tight = v.FiveLeft, v.WeeklyLeft, v.Pending, v.Tight
		x.ResetAt, x.ExhaustionAt, x.Rate, x.Window = v.Reset, v.Exhaustion, v.Rate, v.Window
		if c.Alternative != nil {
			x.Alternative = accountRef(c.Alternative.ID, e.states[c.Alternative.ID])
		}
		if last.ref != "" && last.ref != x.Account {
			x.From = last.ref
			x.Cause = previous
			if c.Basis == "manual" || c.Basis == "pin" {
				x.Cause = c.Basis
			} else if previous == "ready" {
				x.Cause = d.switchBasis
				if x.Cause == "" {
					x.Cause = "identity_changed"
				}
			}
		}
		if model != "" {
			if e.routes.last == nil || len(e.routes.last) >= 256 && last.ref == "" {
				e.routes.last = make(map[string]lastRoute)
			}
			e.routes.last[model] = lastRoute{id: d.AuthID, ref: x.Account}
		}
	}
	e.archive.add(x)
}

// Only a host-reported execution can supply an error or a recovery. Use an
// opaque, per-process trace reference; no correlation by time or model alone.
func (e *engine) recordExecution(r pluginapi.UsageRecord, s accountState, known bool, now time.Time) {
	model := routeModel(r.Model)
	if !known {
		s = accountState{Index: r.AuthIndex}
	}
	x := routeEvent{Kind: "execution", At: now, Model: historyModel(model), Account: accountRef(r.AuthID, s), Failed: r.Failed, Trace: eventRef(r.TraceID, true), Selection: eventRef(r.SelectionID, false)}
	mem := &e.routes
	if r.Failed {
		if status := r.Failure.StatusCode; status >= 400 && status <= 599 {
			x.Status = status
		}
		if x.Trace != "" {
			if mem.failures == nil || len(mem.failures) >= 4096 {
				mem.failures = make(map[string]lastRoute)
			}
			mem.failures[x.Trace] = lastRoute{ref: x.Account, until: now.Add(10 * time.Minute)}
		}
	} else {
		x.Input = max(0, r.Detail.InputTokens)
		x.Output = max(0, r.Detail.OutputTokens)
		x.Cached = min(x.Input, max(0, r.Detail.CachedTokens))
		if failure, ok := mem.failures[x.Trace]; ok {
			x.Failover = failure.ref != x.Account && now.Before(failure.until)
			if x.Failover {
				x.From = failure.ref
			}
			delete(mem.failures, x.Trace)
		}
	}
	// A delayed callback for a replaced member must not steer the new account.
	if p, ok := e.usage.pending[r.SelectionID]; ok && known && now.Before(p.until) && p.key == s.usageKey() && p.model != "" {
		k := routeKey{p.key, p.model}
		if x.Status == 502 || x.Status == 503 || x.Status == 504 {
			if mem.overloads == nil || len(mem.overloads) >= 1024 {
				mem.overloads = make(map[routeKey]time.Time)
			}
			mem.overloads[k] = now.Add(time.Minute)
		} else if !r.Failed && !r.RequestedAt.Before(mem.overloads[k].Add(-time.Minute)) {
			delete(mem.overloads, k)
		}
	}
	e.archive.add(x)
}

// recordEarlyRefillLocked records a confirmed observation, not permission to
// change routing. The member reference is a separate opaque, stable digest so
// multiple credentials for one member are counted only once.
func (e *engine) recordEarlyRefillLocked(s *accountState, window string, before, after float64, now time.Time) {
	if s == nil || s.Snapshot == nil || !validWarmupKey(s.Snapshot.warmupAccountKey) ||
		(window != "five_hour" && window != "weekly") || now.IsZero() ||
		math.IsNaN(before) || math.IsNaN(after) || before < 0 || before > 100 || after < 0 || after > 100 {
		return
	}
	// The caller may be updating a local copy before replacing the map value.
	// Match its host index; prefer the same member if indices are duplicated.
	id, matched := "", false
	for candidate, state := range e.states {
		if s.Index == "" || state.Index != s.Index {
			continue
		}
		same := state.Snapshot != nil && state.Snapshot.warmupAccountKey == s.Snapshot.warmupAccountKey
		if id == "" || same && !matched || same == matched && candidate < id {
			id, matched = candidate, same
		}
	}
	if id == "" || !matched {
		return
	}
	sum := sha256.Sum256([]byte("qfr-history-member\x00" + s.Snapshot.warmupAccountKey))
	e.archive.add(routeEvent{Kind: "early_refill", At: now, Account: accountRef(id, *s), Window: window,
		BeforeUsed: &before, AfterUsed: &after, MemberRef: hex.EncodeToString(sum[:16])})
}

// This is the last observed balance, not a claim about actual unused quota.
// Ignore moving idle timers, early credits, stale gaps and identity changes.
func (e *engine) recordRollover(id string, prev, s accountState, now time.Time) {
	old, q := prev.Snapshot, s.Snapshot
	if old == nil || q == nil || prev.LastError != "" || s.LastError != "" || old.ambiguous || q.ambiguous || old.confirmedFree() || q.PlanType != old.PlanType ||
		!validWarmupKey(q.warmupAccountKey) || old.warmupAccountKey != q.warmupAccountKey || old.tokenDigest != q.tokenDigest ||
		prev.resetConfirmation != nil || e.resetBusy[q.warmupAccountKey] || !q.ReadAt.After(old.ReadAt) || q.ReadAt.Sub(old.ReadAt) > min(e.cfg.MaxAge, 3*time.Minute) || q.ReadAt.After(now) {
		return
	}
	before := readings(old)
	for i, w := range readings(q) {
		b := before[i]
		if b == nil || w == nil || b.Used <= 0 || b.Used > 100 || b.End <= old.ReadAt.Unix() || b.End > q.ReadAt.Unix() || w.End <= q.ReadAt.Unix() || w.End-b.End <= int64(warmupResetJitter/time.Second) {
			continue
		}
		end := time.Unix(b.End, 0).UTC()
		left := 100 - b.Used
		e.archive.add(routeEvent{Kind: "reset", At: now, Account: accountRef(id, s), Window: [2]string{"5h", "weekly"}[i], Left: &left, SampledAt: &old.ReadAt, ResetAt: &end})
	}
}

func (p *pluginRuntime) historyManagement(req pluginapi.ManagementRequest, headers http.Header) pluginapi.ManagementResponse {
	headers.Set("Content-Type", "application/json")
	reply := func(status int, body []byte) pluginapi.ManagementResponse {
		return pluginapi.ManagementResponse{StatusCode: status, Headers: headers, Body: body}
	}
	e := p.active.Load()
	if e == nil {
		return reply(503, []byte(`{"error":"stopped"}`))
	}
	var before uint64
	if v := req.Query.Get("before"); v != "" {
		n, err := strconv.ParseUint(v, 10, 53)
		if err != nil || n == 0 {
			return reply(400, []byte(`{"error":"invalid_cursor"}`))
		}
		before = n
	}
	page := e.archive.page(e.now(), before)
	e.mu.RLock()
	for id, s := range e.states {
		if len(page.Accounts) >= monitorAccountLimit {
			break
		}
		page.Accounts[accountRef(id, s)] = safeLabel(id)
	}
	e.mu.RUnlock()
	e.claude.accountNames(page.Accounts)
	raw, err := json.Marshal(page)
	if err != nil || len(raw) > 8<<20 {
		return reply(503, []byte(`{"error":"history_unavailable"}`))
	}
	return reply(200, raw)
}
