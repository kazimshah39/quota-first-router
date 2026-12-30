package main

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const affinityTTL = 10 * time.Minute

// affinityMemory is only accessed under engine.mu and is never persisted.
type affinityMemory struct {
	entries map[[32]byte]*list.Element
	lru     list.List
}
type affinityEntry struct {
	digest [32]byte
	key    string
	until  time.Time
}

// rememberAffinityLocked never lets a pin, trial or unhealthy choice teach affinity.
func (e *engine) rememberAffinityLocked(d decision, digest [32]byte, now time.Time) {
	if d.AuthID == "" || d.Comparison == nil || d.Comparison.Basis == "manual" || d.Comparison.Basis == "pin" {
		return
	}
	// choose only admits a trial when RoutingStatus is trial_ready.
	s, exists := e.states[d.AuthID]
	if !exists || s.LastError != "" || s.RoutingStatus != "" {
		return
	}
	if key := s.usageKey(); key != "index:" {
		e.affinity.put(digest, key, now)
	}
}

func affinityDigest(model string, req pluginapi.SchedulerPickRequest) ([32]byte, bool) {
	if model == "" {
		return [32]byte{}, false
	}
	scope, _ := req.Options.Metadata["caller_scope"].(string)
	session, _ := req.Options.Metadata["canonical_session_id"].(string)
	parts := []string{"unscoped", model}
	if strings.TrimSpace(scope) != "" && strings.TrimSpace(session) != "" {
		parts = []string{"scoped", model, scope, session}
	}
	h := sha256.New()
	for _, s := range parts {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	return digest, true
}

func (m *affinityMemory) get(d [32]byte, now time.Time) string {
	e := m.entries[d]
	if e == nil {
		return ""
	}
	v := e.Value.(affinityEntry)
	if !now.Before(v.until) {
		delete(m.entries, d)
		m.lru.Remove(e)
		return ""
	}
	m.lru.MoveToFront(e)
	return v.key
}

func (m *affinityMemory) put(d [32]byte, key string, now time.Time) {
	if m.entries == nil {
		m.entries = make(map[[32]byte]*list.Element)
	}
	if e := m.entries[d]; e != nil {
		e.Value = affinityEntry{d, key, now.Add(affinityTTL)}
		m.lru.MoveToFront(e)
		return
	}
	if m.lru.Len() >= 2048 {
		old := m.lru.Back()
		delete(m.entries, old.Value.(affinityEntry).digest)
		m.lru.Remove(old)
	}
	m.entries[d] = m.lru.PushFront(affinityEntry{d, key, now.Add(affinityTTL)})
}
