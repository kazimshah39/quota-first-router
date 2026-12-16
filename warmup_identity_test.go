package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func testMemberToken(workspace, user, tag string) string {
	raw, _ := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": workspace, "chatgpt_user_id": user}, "jti": tag})
	return "e30." + base64.RawURLEncoding.EncodeToString(raw) + ".test"
}

func TestWarmupMemberIdentity(t *testing.T) {
	for _, tc := range []struct{ name, workspace, token, want string }{
		{"member A", "shared", testMemberToken("shared", "member-A", "old"), warmupMemberKey("shared", "member-A")},
		{"rotated A", "shared", testMemberToken("shared", "member-A", "new"), warmupMemberKey("shared", "member-A")},
		{"member B", "shared", testMemberToken("shared", "member-B", "old"), warmupMemberKey("shared", "member-B")},
		{"member A in another workspace", "another", testMemberToken("another", "member-A", "old"), warmupMemberKey("another", "member-A")},
		{"wrong workspace", "shared", testMemberToken("other", "member-A", "old"), ""},
		{"no workspace", "", testMemberToken("", "member-A", "old"), ""},
		{"no user", "shared", testMemberToken("shared", "", "old"), ""},
		{"invalid user", "shared", testMemberToken("shared", "member A", "old"), ""},
		{"opaque token", "shared", "opaque", ""},
		{"malformed jwt", "shared", "a.?.b", ""},
		{"too many sections", "shared", testMemberToken("shared", "member-A", "old") + ".part", ""},
		{"oversized claim", "shared", "a." + strings.Repeat("A", 32769) + ".b", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := credential{AccountID: tc.workspace, AccessToken: tc.token}
			if actual := c.warmupMemberKey(); actual != tc.want {
				t.Fatalf("key = %q, want %q", actual, tc.want)
			}
		})
	}
	if warmupMemberKey("shared", "member-A") == warmupMemberKey("shared", "member-B") ||
		warmupMemberKey("shared", "member-A") == warmupMemberKey("another", "member-A") {
		t.Fatal("identity collision between members or workspaces")
	}
}

func TestWarmupDispatchRechecksMember(t *testing.T) {
	key := warmupMemberKey("shared", "member-A")
	for _, tc := range []struct{ user, status string }{
		{"member-A", ""}, {"member-B", warmupIdentityUnclear}, {"", warmupIdentityUnclear},
	} {
		raw, _ := json.Marshal(credential{Type: "codex", AccountID: "shared", AccessToken: testMemberToken("shared", tc.user, "refreshed")})
		e := newEngine(&fakeHost{raw: raw}, nil, config{})
		if _, got := e.warmupCredential(warmupCandidate{key: key}); got != tc.status {
			t.Errorf("user %q: status %q, want %q", tc.user, got, tc.status)
		}
	}
}

func TestWarmupMonitorFlagsAmbiguousIdentity(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	cfg := config{WarmupEnabled: true, WarmupModel: "gpt-test", MaxAge: 5 * time.Minute}
	e := newEngine(nil, nil, cfg)
	e.now = func() time.Time { return now }
	for id, user := range map[string]string{"a": "member-A", "a-copy": "member-A", "b": "member-B", "unknown": ""} {
		q := warmupSnapshot(now, now.Add(warmupWindow), 0)
		if user != "" {
			q.warmupAccountKey = warmupMemberKey("shared", user)
		} else {
			q.warmupAccountKey = ""
		}
		mark := now.Add(-time.Minute)
		e.states[id] = accountState{Snapshot: &q, Index: id, WarmupStatus: "pending", WarmupCycle: mark, WarmupFirstReady: mark,
			WarmupWindow: warmupWindowState{key: q.warmupAccountKey, idleSince: mark, idlePairStart: mark}}
	}
	for _, a := range e.monitor().Accounts {
		want := warmupIdentityUnclear
		if a.ID == "b" {
			want = "pending"
		}
		if a.WarmupStatus != want || a.Availability != "ready" {
			t.Errorf("%s: status %s, availability %s", a.ID, a.WarmupStatus, a.Availability)
		}
	}
	for id, s := range e.states {
		c := warmupCandidate{id: id, index: id, key: s.Snapshot.warmupAccountKey, cycle: s.WarmupCycle, first: s.WarmupWindow.idlePairStart}
		if got := e.warmupStillReady(c); got != (id == "b") {
			t.Errorf("%s: allowed = %t", id, got)
		}
	}
}
