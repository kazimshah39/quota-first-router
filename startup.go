package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	startupFile  = "startup-restrictions.json"
	startupLimit = 256
	startupBytes = 128 << 10
	startupTTL   = 5 * time.Minute
)

// The scheduler can only read active rows. Rows decoded from disk start out
// pending until the worker sees the same auth index, member and credential.
// engine.mu protects both maps; manual.writer serializes disk writes and close.
type startupRestrictions struct {
	pending, active map[string]startupRestriction
	maxAge          time.Duration
	graceEnd        time.Time
	saved           string // last file contents, under manual.writer only
}

type startupRestriction struct {
	Index   string    `json:"auth_index"`
	Member  string    `json:"member"`
	Digest  string    `json:"token_digest"`
	Reason  string    `json:"reason"`
	ReadAt  time.Time `json:"read_at"`
	ResetAt time.Time `json:"reset_at,omitzero"`
}

// CPA's opaque auth ID can contain a filename or email. Hash it for storage;
// neither the ID nor the index can establish membership on its own.
func startupAuthKey(id string) string {
	sum := sha256.Sum256([]byte("qfr-startup-auth\x00" + id))
	return hex.EncodeToString(sum[:])
}

func (r startupRestriction) fresh(now time.Time, maxAge time.Duration) bool {
	return !r.ReadAt.IsZero() && !r.ReadAt.After(now) && now.Sub(r.ReadAt) < min(maxAge, startupTTL) &&
		(r.ResetAt.IsZero() || r.ResetAt.After(now))
}

func (r startupRestriction) valid(now time.Time, maxAge time.Duration) bool {
	if !r.fresh(now, maxAge) || r.Index == "" || len(r.Index) > 64 || !validWarmupKey(r.Member) || !validWarmupKey(r.Digest) {
		return false
	}
	// CPA's auth index is an opaque short digest, not a path. Keep fields
	// to ASCII digits and letters so the byte bound also applies on disk.
	for i := range len(r.Index) {
		b := r.Index[i]
		if b < '0' || b > '9' && (b < 'A' || b > 'Z') && (b < 'a' || b > 'z') {
			return false
		}
	}
	switch r.Reason {
	case "free_plan_excluded":
		return r.ResetAt.IsZero()
	case "exhausted":
		return r.ResetAt.After(now) && r.ResetAt.Sub(r.ReadAt) <= 7*24*time.Hour+warmupResetJitter
	default:
		return false
	}
}

func (s *startupRestrictions) reason(c pluginapi.SchedulerAuthCandidate, now time.Time) string {
	member := c.Attributes["qfr_member"]
	if s == nil || len(s.active) == 0 || c.ID == "" || c.Provider != "codex" || member == "" || c.Attributes["qfr_trial"] == "1" {
		return ""
	}
	r, ok := s.active[startupAuthKey(c.ID)]
	if !ok || r.Member != member || !r.fresh(now, s.maxAge) {
		return ""
	}
	return r.Reason
}

// Called under engine.mu on removal, reindexing, a credential write, or a
// completed quota read. A replaced row must not reappear if its snapshot is
// subsequently cleared; only a new process can use the new disk record.
func (e *engine) invalidateStartupRestrictionLocked(id string) {
	if len(e.startup.active)+len(e.startup.pending) == 0 {
		return
	}
	key := startupAuthKey(id)
	delete(e.startup.active, key)
	delete(e.startup.pending, key)
}

// A failed provider read can still reveal a changed local credential.
// Called under engine.mu; this check never does I/O.
func (e *engine) startupCredentialChangedLocked(id string, q quotaSnapshot) bool {
	if len(e.startup.active) == 0 {
		return false
	}
	r, ok := e.startup.active[startupAuthKey(id)]
	return ok && (q.warmupAccountKey != r.Member || q.tokenDigest != r.Digest)
}

// Called after opening the locked private root and before publishing the engine.
func (e *engine) loadRestrictions() {
	p := &e.manual
	p.writer.Lock()
	defer p.writer.Unlock()
	e.startup = startupRestrictions{maxAge: e.cfg.MaxAge, saved: "{}"}
	if p.root == nil {
		return
	}
	if _, err := p.root.Lstat(startupFile); errors.Is(err, os.ErrNotExist) {
		return
	}
	f, err := openWarmupRegular(p.root, startupFile)
	if err == nil {
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, startupBytes+1))
		var records map[string]startupRestriction
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if err == nil && len(data) <= startupBytes && d.Decode(&records) == nil && d.Decode(new(any)) == io.EOF && records != nil && len(records) <= startupLimit {
			now := e.now()
			for key, r := range records {
				if !validWarmupKey(key) || !r.valid(now, e.cfg.MaxAge) {
					delete(records, key)
				}
			}
			e.startup.pending, e.startup.saved = records, string(data)
			return
		}
	}
	e.startup.saved = ""
	e.observations.incident("codex", "", "startup", "restriction_read_failed", e.now())
}

// Called by the sequential quota worker after a successful roster pass and
// before any quota fetch. Get is a local CPA credential read, not a quota or
// inference request. Only accounts with a pending restriction need this check.
func (e *engine) verifyStartupRestrictions(ctx context.Context, entries []pluginapi.HostAuthFileEntry) {
	type target struct{ id, key, index, stamp string }
	e.mu.Lock()
	if len(e.startup.pending) == 0 {
		e.mu.Unlock()
		return
	}
	now := e.now()
	if e.startup.graceEnd.IsZero() {
		e.startup.graceEnd = now.Add(2 * time.Minute)
	}
	// An explicit disabled or reindexed credential is authoritative even
	// before the rest of CPA's roster has finished loading.
	for _, entry := range entries {
		if entry.ID == "" {
			continue
		}
		key := startupAuthKey(entry.ID)
		if r, ok := e.startup.pending[key]; ok && (entry.Disabled || entry.Status == "disabled" || entry.AuthIndex != "" && entry.AuthIndex != r.Index) {
			delete(e.startup.pending, key)
		}
	}
	targets := make([]target, 0, len(e.startup.pending))
	indices := make(map[string]int)
	for id, s := range e.states {
		indices[s.Index]++
		key := startupAuthKey(id)
		if r, ok := e.startup.pending[key]; ok && s.Provider == "codex" && s.Index == r.Index && s.Snapshot == nil && s.RoutingStatus != "sign_in" {
			targets = append(targets, target{id, key, s.Index, s.Stamp})
		}
	}
	seen := make(map[string]bool, len(targets))
	for _, t := range targets {
		seen[t.key] = indices[t.index] == 1
	}
	for key, r := range e.startup.pending {
		if !r.fresh(now, e.startup.maxAge) || !seen[key] && !now.Before(e.startup.graceEnd) {
			delete(e.startup.pending, key)
		}
	}
	e.mu.Unlock()

	for _, t := range targets {
		if !seen[t.key] {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		raw, err := e.host.Get(t.index)
		if ctx.Err() != nil {
			return
		}
		var c credential
		var member, digest string
		if err == nil && json.Unmarshal(raw, &c) == nil && !c.Disabled && c.BaseURL == "" &&
			(strings.TrimSpace(c.Type) == "" || c.Type == "codex") && strings.TrimSpace(c.AccessToken) != "" {
			member, digest = c.warmupMemberKey(), tokenDigest(c)
		}
		e.mu.Lock()
		r, ok := e.startup.pending[t.key]
		delete(e.startup.pending, t.key)
		s := e.states[t.id]
		if ok && member == r.Member && digest == r.Digest && r.fresh(e.now(), e.startup.maxAge) &&
			s.Index == t.index && s.Stamp == t.stamp && s.Snapshot == nil && s.RoutingStatus != "sign_in" {
			if e.startup.active == nil {
				e.startup.active = make(map[string]startupRestriction)
			}
			e.startup.active[t.key] = r
		}
		e.mu.Unlock()
	}
}

func buildStartupRestriction(s accountState, now time.Time, maxAge time.Duration) (startupRestriction, bool) {
	q := s.Snapshot
	if q == nil || q.Provider != "codex" || s.Provider != "codex" || s.LastError != "" || s.RoutingStatus == "sign_in" || s.resetConfirmation != nil {
		return startupRestriction{}, false
	}
	r := startupRestriction{Index: s.Index, Member: q.warmupAccountKey, Digest: q.tokenDigest, ReadAt: q.ReadAt.UTC()}
	if q.confirmedFree() {
		r.Reason = "free_plan_excluded"
		return r, r.valid(now, maxAge)
	}
	if q.ambiguous || !r.fresh(now, maxAge) {
		return startupRestriction{}, false
	}
	// Only an explicit, absolute, account-wide standard window can survive
	// startup. Model gates, synthetic denials and unknown resets cannot.
	for i, w := range [2]*quotaReading{q.recoveryFive, q.recoveryWeek} {
		if w == nil || w.Used != 100 {
			continue
		}
		end := time.Unix(w.End, 0).UTC()
		if horizon := [...]time.Duration{warmupWindow, 7 * 24 * time.Hour}[i]; !end.After(now) || end.Sub(r.ReadAt) > horizon+warmupResetJitter {
			continue
		}
		if r.ResetAt.IsZero() || end.Before(r.ResetAt) {
			r.ResetAt = end
		}
	}
	r.Reason = "exhausted"
	return r, r.valid(now, maxAge)
}

// Called outside engine.mu by the quota worker. Do not touch the file when
// the set and original timestamps have not changed (including on shutdown).
func (e *engine) saveRestrictions() {
	p := &e.manual
	p.writer.Lock()
	defer p.writer.Unlock()
	if p.root == nil {
		return
	}
	now := e.now()
	records := make(map[string]startupRestriction)
	e.mu.RLock()
	for _, rows := range []map[string]startupRestriction{e.startup.pending, e.startup.active} {
		for key, r := range rows {
			if r.fresh(now, e.cfg.MaxAge) && !e.resetBusy[r.Member] {
				records[key] = r
			}
		}
	}
	for id, s := range e.states {
		if id != "" && !e.resetBusy[s.usageKey()] {
			if r, ok := buildStartupRestriction(s, now, e.cfg.MaxAge); ok {
				records[startupAuthKey(id)] = r
				if len(records) > startupLimit {
					break
				}
			}
		}
	}
	e.mu.RUnlock()
	// Do not persist an arbitrary, changing subset of oversized rosters.
	if len(records) > startupLimit {
		clear(records)
	}
	data, err := json.Marshal(records)
	if err == nil && string(data) == e.startup.saved {
		return
	}
	if err == nil && len(data) <= startupBytes && writePrivateState(p.root, startupFile, data) == nil {
		e.startup.saved = string(data)
		return
	}
	// Do not leave an obsolete restriction behind when replacement fails.
	_ = p.root.Remove(startupFile)
	e.startup.saved = ""
	e.observations.incident("codex", "", "startup", "restriction_write_failed", now)
}
