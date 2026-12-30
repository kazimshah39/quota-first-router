package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/gofrs/flock"
)

const claudePriorityFile = "claude-priority.json"

// The Claude choice is independent of the Codex one. It ends at that login's 5h
// reset, when 5h or weekly is used up, or when the login is removed, disabled
// or replaced. A choice made before the timer starts binds to the first one.
type claudePriority struct {
	writer sync.Mutex // serializes changes and disk writes
	root   *os.Root
	lock   *flock.Flock
	// Protected by claudePool.mu.
	revision string
	choice   priorityChoice
	// Protected by writer.
	idleSeen time.Time // latest proof that the chosen timer had not started
	restored bool
	graceEnd time.Time
}

func (c *claudePool) openPriority() {
	p := &c.priority
	p.writer.Lock()
	defer p.writer.Unlock()
	root, lock, ok := lockPrivateState(c.cfg.WarmupDirectory, claudePriorityFile+".lock")
	if !ok {
		return
	}
	var choice priorityChoice
	if _, err := root.Lstat(claudePriorityFile); !errors.Is(err, os.ErrNotExist) {
		valid := false
		if f, err := openWarmupRegular(root, claudePriorityFile); err == nil {
			data, err := io.ReadAll(io.LimitReader(f, 4097))
			f.Close()
			valid = err == nil && len(data) <= 4096 && json.Unmarshal(data, &choice) == nil && c.validChoice(choice)
		}
		if !valid {
			lock.Unlock()
			root.Close()
			return
		}
	}
	p.root, p.lock = root, lock
	p.restored, p.graceEnd, p.idleSeen = choice.ID != "", time.Time{}, choice.Since
	c.locked(func() { p.choice, p.revision = choice, rand.Text() })
}

func (c *claudePool) validChoice(v priorityChoice) bool {
	if v == (priorityChoice{}) {
		return true
	}
	now := c.now()
	return v.ID != "" && v.Index != "" && validWarmupKey(v.Member) && !v.Since.IsZero() && !v.Since.After(now) &&
		(v.Until.IsZero() || v.Until.After(v.Since) && !v.Until.After(now.Add(claudeFiveSpan)))
}

func (c *claudePool) closePriority() {
	if c == nil {
		return
	}
	p := &c.priority
	p.writer.Lock()
	defer p.writer.Unlock()
	if p.root == nil {
		return
	}
	c.locked(func() { p.revision, p.choice = "", priorityChoice{} })
	p.lock.Unlock()
	p.root.Close()
	p.root = nil
}

// Called under writer, never under mu. User actions are acknowledged only after
// durable replacement. Automatic removal always stops the override.
func (c *claudePool) savePriority(choice priorityChoice, automatic bool) bool {
	p := &c.priority
	raw, err := json.Marshal(choice)
	ok := err == nil && len(raw) <= 4096 && writePrivateState(p.root, claudePriorityFile, raw) == nil
	if !ok && !automatic {
		return false
	}
	if !ok {
		// Best effort: don't leave an obsolete preference to restore on restart.
		_ = p.root.Remove(claudePriorityFile)
		choice = priorityChoice{}
		c.observations.incident(claudeProvider, "", "priority", "priority_write_failed", c.now())
	}
	c.locked(func() { p.choice, p.revision = choice, rand.Text() })
	p.restored, p.graceEnd, p.idleSeen = false, time.Time{}, choice.Since
	return ok
}

// reconcilePriority ends or binds the choice from the latest cached state.
func (c *claudePool) reconcilePriority(disabled map[string]bool) {
	p := &c.priority
	p.writer.Lock()
	defer p.writer.Unlock()
	if p.root == nil {
		return
	}
	var choice priorityChoice
	var a claudeAccount
	listed, found := false, false
	c.locked(func() {
		choice, listed = p.choice, c.listed
		if row := c.accounts[choice.ID]; row != nil {
			a, found = *row, true
			a.models = nil
		}
	})
	if choice.ID == "" || !listed {
		return
	}
	now := c.now()
	if p.restored && p.graceEnd.IsZero() {
		p.graceEnd = now.Add(2 * time.Minute)
	}
	five := a.five.state(now)
	switch {
	case choice.expired(now) || disabled[choice.ID]:
	case !found && p.restored && now.Before(p.graceEnd):
		// CPA may still be loading its roster after a restart.
		return
	case !found || a.index != choice.Index:
	case a.identity == "":
		// The file could not be read; wait for proof either way.
		return
	case a.member != choice.Member || five == "exhausted" || a.weekly.state(now) == "exhausted":
	case !choice.Until.IsZero():
		// A later or vanished window means the chosen allowance is over.
		if !a.five.known || !a.five.at.After(choice.Since) || warmupClose(a.five.reset.Sub(choice.Until), claudeResetSame) {
			return
		}
	default:
		// The timer had not started. Bind to the first one, unless there was
		// a gap long enough for a whole window to come and go unseen.
		if now.Sub(p.idleSeen) >= warmupWindow {
			break
		}
		if five != "ready" {
			return
		}
		if a.five.reset.IsZero() {
			p.idleSeen = a.five.at
			return
		}
		choice.Until = a.five.reset
		c.savePriority(choice, true)
		return
	}
	c.savePriority(priorityChoice{}, true)
}

// preferredLocked returns the chosen login while it can serve the model.
func (c *claudePool) preferredLocked(model string, now time.Time) string {
	choice := c.priority.choice
	if choice.ID == "" || choice.expired(now) {
		return ""
	}
	a := c.accounts[choice.ID]
	if a == nil || a.index != choice.Index || a.member != choice.Member || a.availability(model, now) != "ready" ||
		!choice.Until.IsZero() && !warmupClose(a.five.reset.Sub(choice.Until), claudeResetSame) {
		return ""
	}
	return choice.ID
}

func (c *claudePool) priorityViewLocked(now time.Time) *priorityView {
	p := &c.priority
	if p.revision == "" {
		return nil
	}
	v := &priorityView{Revision: p.revision}
	if choice := p.choice; choice.ID != "" && !choice.expired(now) {
		v.Index, v.Paused = choice.Index, c.preferredLocked("", now) == ""
		if !choice.Until.IsZero() {
			v.Until = &choice.Until
		}
	}
	return v
}

// eligibleLocked finds the single login a card refers to, if it may be chosen.
func (c *claudePool) eligibleLocked(index, key string, now time.Time) (string, *claudeAccount) {
	var id string
	var a *claudeAccount
	for name, row := range c.accounts {
		if row.index != index {
			continue
		}
		if a != nil {
			return "", nil
		}
		id, a = name, row
	}
	if a == nil || c.listErr != "" || a.member == "" || key == "" || a.priorityKey != key || a.availability("", now) != "ready" {
		return "", nil
	}
	for name, row := range c.accounts {
		if name != id && row.member == a.member {
			return "", nil
		}
	}
	return id, a
}

func (c *claudePool) changePriority(action priorityAction) (status int, code string) {
	if c == nil || c.failed.Load() {
		return 503, "priority_unavailable"
	}
	status, code = 503, "priority_unavailable"
	defer c.recoverFailure()
	p := &c.priority
	p.writer.Lock()
	defer p.writer.Unlock()
	if p.root == nil {
		return status, code
	}
	var revision, id string
	c.locked(func() {
		revision = p.revision
		id, _ = c.eligibleLocked(action.Index, action.Key, c.now())
	})
	if action.Revision != revision {
		return 409, "stale_priority"
	}
	var choice priorityChoice
	if action.Action == "set" {
		if id == "" {
			return 409, "not_eligible"
		}
		// The file may have changed since the card was drawn.
		cred, err := c.readCredential(action.Index)
		now := c.now()
		c.locked(func() {
			id, a := c.eligibleLocked(action.Index, action.Key, now)
			if err == nil && a != nil && !cred.Disabled && cred.member() == a.member {
				choice = priorityChoice{ID: id, Index: a.index, Member: a.member, Since: now.UTC()}
				if !a.five.reset.IsZero() {
					choice.Until = a.five.reset.UTC()
				}
			}
		})
		if choice.ID == "" {
			return 409, "not_eligible"
		}
	}
	if !c.savePriority(choice, false) {
		return status, code
	}
	return 200, ""
}
