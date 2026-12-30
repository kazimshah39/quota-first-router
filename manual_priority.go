package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gofrs/flock"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const manualPriorityPath = "/v0/management/plugins/" + pluginID + "/manual-priority"
const priorityFile = "manual-priority.json"

// The member and credential must both match. Until is immutable once the
// timer starts. An idle horizon is not a deadline and must never extend one.
type priorityChoice struct {
	ID     string    `json:"id"`
	Index  string    `json:"index"`
	Member string    `json:"member"`
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
}

type priorityView struct {
	Revision string     `json:"revision"`
	Index    string     `json:"auth_index,omitempty"`
	Until    *time.Time `json:"until,omitempty"`
	Paused   bool       `json:"paused,omitempty"`
}

type priorityAction struct {
	Provider string `json:"provider"`
	Action   string `json:"action"`
	Revision string `json:"revision"`
	Index    string `json:"auth_index"`
	Key      string `json:"priority_key"`
}

type manualPriority struct {
	// Serialize changes and disk writes separately from the scheduler lock.
	writer sync.Mutex
	root   *os.Root
	lock   *flock.Flock
	// Readers use only these fields, protected by engine.mu.
	revision string
	choice   priorityChoice
	// Protected by writer. Only a restored choice gets startup grace.
	restored bool
	seen     bool
	graceEnd time.Time
}

// lockPrivateState opens the private directory and takes an exclusive lock.
func lockPrivateState(directory, name string) (*os.Root, *flock.Flock, bool) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, nil, false
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if errors.Is(err, os.ErrExist) {
		file, err = openWarmupRegular(root, name)
	}
	if err != nil {
		root.Close()
		return nil, nil, false
	}
	file.Close()
	lock := flock.New(filepath.Join(directory, name), flock.SetFlag(os.O_RDWR), flock.SetPermissions(0600))
	if ok, err := lock.TryLock(); err != nil || !ok {
		root.Close()
		return nil, nil, false
	}
	return root, lock, true
}

func (e *engine) openPriority() {
	// openCPAConnection has validated the private directory and local key.
	root, lock, ok := lockPrivateState(e.cfg.WarmupDirectory, priorityFile+".lock")
	if !ok {
		return
	}
	p := &e.manual
	p.root, p.lock = root, lock
	p.restored, p.seen, p.graceEnd = false, false, time.Time{}
	if _, err := root.Lstat(priorityFile); !errors.Is(err, os.ErrNotExist) {
		f, err := openWarmupRegular(root, priorityFile)
		if err != nil {
			e.closePriority()
			return
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 4097))
		var c priorityChoice
		if err != nil || len(data) > 4096 || json.Unmarshal(data, &c) != nil || c != (priorityChoice{}) &&
			(c.ID == "" || c.Index == "" || !validWarmupKey(c.Member) || c.Since.IsZero() || c.Since.After(e.now()) || !c.Until.IsZero() && (!c.Until.After(c.Since) || c.Until.After(e.now().Add(warmupWindow+warmupResetJitter)))) {
			e.closePriority()
			return
		}
		p.choice = c
		p.restored, p.seen, p.graceEnd = c.ID != "", false, time.Time{}
		// If a whole allowance could have passed while offline, there is no
		// proof that an unbound timer still belongs to the original choice.
		if c.ID != "" && c.Until.IsZero() && e.now().Sub(c.Since) >= warmupWindow {
			e.savePriority(priorityChoice{}, true)
		}
	}
	p.revision = rand.Text()
}

func (e *engine) closePriority() {
	p := &e.manual
	p.writer.Lock()
	defer p.writer.Unlock()
	if p.root != nil {
		e.mu.Lock()
		p.revision, p.choice = "", priorityChoice{}
		e.mu.Unlock()
		p.lock.Unlock()
		p.root.Close()
		p.root = nil
	}
}

// Called under writer, never under engine.mu. User actions are acknowledged
// only after durable replacement. Automatic removal always stops the override.
func (e *engine) savePriority(c priorityChoice, automatic bool) bool {
	p := &e.manual
	raw, err := json.Marshal(c)
	ok := err == nil && len(raw) <= 4096 && writePrivateState(p.root, priorityFile, raw) == nil
	if !ok && !automatic {
		return false
	}
	revision := rand.Text()
	e.mu.Lock()
	if !ok {
		// Best effort: don't leave an obsolete preference to restore on restart.
		_ = p.root.Remove(priorityFile)
		c = priorityChoice{}
		e.observations.incident("codex", "", "priority", "priority_write_failed", e.now())
	}
	p.choice, p.revision = c, revision
	p.restored, p.seen, p.graceEnd = false, false, time.Time{}
	e.mu.Unlock()
	return ok
}

func priorityWindow(s accountState, now time.Time) (end time.Time, known bool) {
	q := s.Snapshot
	if q == nil || q.ambiguous || !q.warmupAbsoluteReset || !q.warmupFiveHourReported || q.FiveHour == nil || q.FiveHour.ResetsAt == nil || q.FiveHour.Utilization == nil {
		return
	}
	end = *q.FiveHour.ResetsAt
	if !end.After(now) || end.Sub(q.ReadAt) > warmupWindow+warmupIdleSlack {
		return time.Time{}, false
	}
	if !s.WarmupWindow.idleSince.IsZero() {
		return time.Time{}, true
	}
	// At 0%, wait for a fixed timestamp before pinning a possibly sliding timer.
	return end, end.Sub(q.ReadAt) <= warmupWindow+warmupResetJitter && (*q.FiveHour.Utilization > 0 || s.WarmupWindow.activeRead.Equal(q.ReadAt) || end.Sub(q.ReadAt) < warmupWindow-warmupIdleSlack)
}

func (e *engine) canPrioritizeLocked(s accountState, now time.Time) bool {
	q := s.Snapshot
	if e.failed.Load() || e.listErr != "" || s.LastError != "" || !s.routingConfirmed || s.RoutingStatus != "" ||
		q == nil || q.confirmedFree() || !validWarmupKey(q.warmupAccountKey) || e.resetBusy[q.warmupAccountKey] ||
		q.availability("", now, e.cfg.MaxAge) != "ready" {
		return false
	}
	_, known := priorityWindow(s, now)
	return known
}

// The pin belongs to one uninterrupted, eligible allowance, not a poll.
// The roster replaces the whole state on credential writes and reindexing.
// Idle horizons slide; only a continuous pair of observations keeps the key.
func (e *engine) nextPriorityKey(prev, next accountState, now time.Time) string {
	if e.manual.revision == "" || !e.canPrioritizeLocked(next, now) {
		return ""
	}
	if prev.priorityKey != "" && prev.Index == next.Index && e.canPrioritizeLocked(prev, now) {
		old, cur := prev.Snapshot, next.Snapshot
		before, _ := priorityWindow(prev, now)
		after, _ := priorityWindow(next, now)
		if old.warmupAccountKey == cur.warmupAccountKey && old.tokenDigest == cur.tokenDigest &&
			cur.ReadAt.After(old.ReadAt) && before.Equal(after) && prev.WarmupWindow.idleSince.Equal(next.WarmupWindow.idleSince) &&
			*cur.FiveHour.Utilization >= *old.FiveHour.Utilization {
			return prev.priorityKey
		}
	}
	return rand.Text()
}

func (e *engine) uniquePriorityLocked(id string, s accountState) bool {
	for other, row := range e.states {
		if other != id && (row.Index == s.Index || row.Snapshot != nil && row.Snapshot.warmupAccountKey == s.Snapshot.warmupAccountKey) {
			return false
		}
	}
	return true
}

func (c priorityChoice) expired(now time.Time) bool {
	return !c.Until.IsZero() && !now.Before(c.Until)
}

func (e *engine) preferredLocked(now time.Time) string {
	c := e.manual.choice
	if c.ID == "" || c.expired(now) {
		return ""
	}
	s := e.states[c.ID]
	if s.Index != c.Index || !e.canPrioritizeLocked(s, now) || s.Snapshot.warmupAccountKey != c.Member || !e.uniquePriorityLocked(c.ID, s) {
		return ""
	}
	end, _ := priorityWindow(s, now)
	if !warmupClose(end.Sub(c.Until), warmupResetJitter) {
		return ""
	}
	return c.ID
}

func (e *engine) priorityViewLocked(now time.Time) *priorityView {
	if e.manual.revision == "" {
		return nil
	}
	v := &priorityView{Revision: e.manual.revision}
	c := e.manual.choice
	if c.ID != "" && !c.expired(now) {
		v.Index, v.Paused = c.Index, e.preferredLocked(now) == ""
		if !c.Until.IsZero() {
			v.Until = &c.Until
		}
	}
	return v
}

// A successful roster can initially be empty or incomplete while CPA starts.
// A definite disabled entry or changed index is not an incomplete roster.
func (e *engine) reconcilePriorityRoster(entries []pluginapi.HostAuthFileEntry) {
	p := &e.manual
	p.writer.Lock()
	defer p.writer.Unlock()
	if p.restored && p.graceEnd.IsZero() {
		p.graceEnd = e.now().Add(2 * time.Minute)
	}
	definite := false
	for _, entry := range entries {
		if entry.ID == p.choice.ID && entry.ID != "" &&
			(entry.Disabled || entry.Status == "disabled" || entry.AuthIndex != "" && entry.AuthIndex != p.choice.Index) {
			definite = true
			break
		}
	}
	e.reconcilePriorityLocked("", definite)
}

// A roster pass can remove a credential. Only a fresh quota observation can
// bind an idle window or prove it was replaced. Transport errors just pause.
func (e *engine) reconcilePriority(id string) {
	p := &e.manual
	p.writer.Lock()
	defer p.writer.Unlock()
	e.reconcilePriorityLocked(id, false)
}

func (e *engine) reconcilePriorityLocked(id string, definite bool) {
	p := &e.manual
	c := p.choice
	if c.ID == "" || id != "" && id != c.ID {
		return
	}
	e.mu.RLock()
	s, ok := e.states[c.ID]
	e.mu.RUnlock()
	now := e.now()
	q := s.Snapshot
	switch {
	case c.expired(now) || definite:
	case !ok && p.restored && !p.seen && (p.graceEnd.IsZero() || now.Before(p.graceEnd)):
		return
	case !ok || s.Index != c.Index || s.RoutingStatus == "sign_in" || s.LastError == "quota_http_401" || s.RoutingStatus == "trial_ready" || s.RoutingStatus == "trial_running":
	case q == nil || s.LastError != "" || !warmupFresh(*q, now, e.cfg.MaxAge):
		return
	case q.warmupAccountKey != c.Member || q.confirmedFree() || q.availability("", now, e.cfg.MaxAge) == "exhausted":
	default:
		end, known := priorityWindow(s, now)
		// An idle timer has no fixed reset. After a long gap without
		// evidence we cannot prove a later timer is still the first one.
		if c.Until.IsZero() && !s.WarmupWindow.idleSince.IsZero() && s.WarmupWindow.idleSince.Sub(c.Since) >= warmupWindow {
			break
		}
		if !known {
			return
		}
		if warmupClose(end.Sub(c.Until), warmupResetJitter) {
			p.seen = true
			return
		}
		if c.Until.IsZero() && !end.IsZero() && end.Add(-warmupWindow).After(c.Since.Add(-warmupIdleSlack)) {
			c.Until = end
			e.savePriority(c, true)
			return
		}
	}
	e.savePriority(priorityChoice{}, true)
}

// CPA already gates dispatch and retries. End only this preference on a
// matching standard Codex limit, not on a rate throttle or a model limit.
func (e *engine) priorityFailure(id, index string, at time.Time, body string) {
	p := &e.manual
	p.writer.Lock()
	defer p.writer.Unlock()
	c := p.choice
	if c.ID == "" || id != c.ID || index != c.Index || at.Before(c.Since) || len(body) > 64<<10 {
		return
	}
	var response struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Minutes int    `json:"limit_window_minutes"`
			End     int64  `json:"resets_at"`
			Scope   string `json:"scope"`
			Model   string `json:"model"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(body), &response) != nil {
		return
	}
	r := response.Error
	if r.Type != "usage_limit_reached" || r.Code != "" && r.Code != r.Type || r.Scope == "model" || r.Model != "" || r.End <= at.Unix() {
		return
	}
	e.mu.RLock()
	s := e.states[id]
	e.mu.RUnlock()
	if s.Index != index || s.Snapshot == nil || s.Snapshot.warmupAccountKey != c.Member {
		return
	}
	switch r.Minutes {
	case 300:
		if !c.Until.IsZero() && !warmupClose(time.Unix(r.End, 0).Sub(c.Until), warmupResetJitter) {
			return
		}
	case 10080:
		w := s.Snapshot.weeklyPriorityWindow
		if w == nil || w.ResetsAt == nil || !warmupClose(time.Unix(r.End, 0).Sub(*w.ResetsAt), warmupResetJitter) {
			return
		}
	default:
		return
	}
	e.savePriority(priorityChoice{}, true)
}

// A confirmed credit reset ends this member's old allowance. Do not
// affect another account selected while redemption was in progress.
func (e *engine) endRedeemedPriority(t resetTicket) {
	p := &e.manual
	p.writer.Lock()
	defer p.writer.Unlock()
	if c := p.choice; c.ID != "" && c.ID == t.id && c.Index == t.index && c.Member == t.member {
		e.savePriority(priorityChoice{}, true)
	}
}

func (e *engine) changePriority(a priorityAction) (int, string) {
	p := &e.manual
	p.writer.Lock()
	defer p.writer.Unlock()
	if p.root == nil {
		return 503, "priority_unavailable"
	}
	if a.Revision != p.revision {
		return 409, "stale_priority"
	}
	var c priorityChoice
	if a.Action == "set" {
		id, member, ok := e.resetAccount(a.Index)
		if !ok {
			return 409, "not_eligible"
		}
		target, ok := e.resetTarget(a.Index, id, member)
		if !ok {
			return 409, "not_eligible"
		}
		now := e.now()
		e.mu.RLock()
		s := e.states[id]
		ok = s.Index == a.Index && e.canPrioritizeLocked(s, now) && a.Key != "" && s.priorityKey == a.Key &&
			s.Snapshot.warmupAccountKey == member && s.Snapshot.tokenDigest == tokenDigest(target.credential) && e.uniquePriorityLocked(id, s)
		e.mu.RUnlock()
		if !ok {
			return 409, "not_eligible"
		}
		end, _ := priorityWindow(s, now)
		c = priorityChoice{ID: id, Index: a.Index, Member: member, Since: now.UTC(), Until: end.UTC()}
	}
	if !e.savePriority(c, false) {
		return 503, "priority_unavailable"
	}
	return 200, ""
}

func (p *pluginRuntime) priorityManagement(req pluginapi.ManagementRequest, headers http.Header) pluginapi.ManagementResponse {
	headers.Set("Content-Type", "application/json")
	respond := func(status int, code string) pluginapi.ManagementResponse {
		body, _ := json.Marshal(map[string]any{"ok": status == 200, "code": code})
		return pluginapi.ManagementResponse{StatusCode: status, Headers: headers, Body: body}
	}
	if req.Method != http.MethodPost {
		return respond(405, "invalid_request")
	}
	var a priorityAction
	contentType, _, _ := mime.ParseMediaType(req.Headers.Get("Content-Type"))
	d := json.NewDecoder(bytes.NewReader(req.Body))
	d.DisallowUnknownFields()
	if contentType != "application/json" || len(req.Body) > 1024 || d.Decode(&a) != nil || d.Decode(new(any)) != io.EOF || a.Revision == "" ||
		a.Provider != "codex" && a.Provider != claudeProvider ||
		!(a.Action == "clear" && a.Index == "" && a.Key == "" || a.Action == "set" && a.Index != "" && a.Key != "") {
		return respond(400, "invalid_request")
	}
	e := p.active.Load()
	if e == nil {
		return respond(503, "priority_unavailable")
	}
	if a.Provider == claudeProvider {
		return respond(e.claude.changePriority(a))
	}
	return respond(e.changePriority(a))
}
