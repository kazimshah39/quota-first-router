package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestCodexResetCountIsOptionalAndDoesNotChangeRouting(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct{ field, want string }{
		{"", ""}, {`,"rate_limit_reset_credits":null`, ""},
		{`,"rate_limit_reset_credits":{"available_count":0}`, "0"},
		{`,"rate_limit_reset_credits":{"available_count":3}`, "3"},
		{`,"rate_limit_reset_credits":{"available_count":1.5}`, ""},
		{`,"rate_limit_reset_credits":{"available_count":-1}`, ""},
	} {
		raw := fmt.Sprintf(`{"rate_limit":{"primary_window":{"used_percent":8,"limit_window_seconds":18000,"reset_at":%d},"secondary_window":{"used_percent":9,"limit_window_seconds":604800,"reset_after_seconds":86400}}%s}`, now.Add(time.Hour).Unix(), tc.field)
		q, err := parseCodexQuota([]byte(raw), now)
		got := ""
		if q.ResetCredits != nil {
			got = fmt.Sprint(*q.ResetCredits)
		}
		if err != nil || got != tc.want || q.availability("", now, time.Minute) != "ready" {
			t.Fatalf("field %s: count=%q availability=%s err=%v", tc.field, got, q.availability("", now, time.Minute), err)
		}
	}
}

func TestResetCreditSelection(t *testing.T) {
	now := time.Now()
	past, soon, later := now.Add(-time.Second), now.Add(time.Minute), now.Add(time.Hour)
	credit := func(id, status string, expiry *time.Time) resetCredit {
		return resetCredit{ID: id, Status: status, Type: "codex_rate_limits", ExpiresAt: expiry}
	}
	n := 3
	bank := resetCreditBank{Count: &n, Credits: []resetCredit{credit("infinite", "available", nil), credit("past", "available", &past),
		credit("busy", "redeeming", &soon), credit("later", "available", &later), credit("soon", "available", &soon),
		{ID: "other-type", Type: "other", Status: "available"}}}
	if bank.selectCredit("", now).ID != "soon" || bank.selectCredit("later", now).ID != "later" || bank.selectCredit("past", now).ID != "" || bank.selectCredit("other-type", now).ID != "" {
		t.Fatal("selected the wrong reset credit")
	}
	bank.Credits = append(bank.Credits, credit("soon", "redeemed", nil))
	if bank.selectCredit("", now).ID != "" {
		t.Fatal("accepted an ambiguous provider credit list")
	}
}

func TestManagedResetBoundToAccountAndCredit(t *testing.T) {
	var reads, posts atomic.Int32
	var consumeCode atomic.Pointer[string]
	var withdrawn atomic.Bool
	const workspace, user, index = "shared-workspace", "member-a", "idx"
	var observedKey atomic.Pointer[string]
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("ChatGPT-Account-ID") != workspace || r.Header.Get("Authorization") != "Bearer "+testMemberToken(workspace, user, "original") {
			t.Error("reset used the wrong OAuth account")
		}
		switch r.URL.Path {
		case "/bank":
			reads.Add(1)
			status := "available"
			if withdrawn.Load() {
				status = "redeemed"
			}
			fmt.Fprintf(w, `{"available_count":2,"credits":[{"id":"pinned-credit","status":%q,"reset_type":"codex_rate_limits","expires_at":"2099-01-01T00:00:00Z"},{"id":"other-credit","status":"available","reset_type":"codex_rate_limits"},{"id":"expired-credit","status":"available","expires_at":"2020-01-01T00:00:00Z"},{"id":"retired-credit","status":"redeemed"},{"id":"private-credit","status":"private-upstream-detail"}]}`, status)
		case "/bank/consume":
			posts.Add(1)
			var req struct {
				Credit string `json:"credit_id"`
				Key    string `json:"redeem_request_id"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Credit != "pinned-credit" || len(req.Key) != 36 {
				t.Error("POST did not match selected credit and idempotency key")
			}
			if prior := observedKey.Swap(&req.Key); prior != nil && *prior != req.Key {
				t.Error("repeat explicit confirmation did not keep the idempotency key")
			}
			if c := consumeCode.Load(); c != nil {
				fmt.Fprintf(w, `{"code":%q}`, *c)
			} else {
				w.WriteHeader(502)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer provider.Close()
	makeCred := func(user string) []byte {
		raw, _ := json.Marshal(credential{Type: "codex", AccountID: workspace, AccessToken: testMemberToken(workspace, user, "original")})
		return raw
	}
	host := &fakeHost{raw: makeCred(user)}
	p := &pluginRuntime{host: host}
	e := newEngine(host, nil, config{})
	p.active.Store(e)
	e.resetProvider = &resetProvider{client: newHTTPFetcher().client, endpoint: provider.URL + "/bank"}
	e.resetCtx = context.Background()
	now := time.Now()
	e.now = func() time.Time { return now }
	q := &quotaSnapshot{ReadAt: now, warmupAccountKey: warmupMemberKey(workspace, user)}
	e.states["a.json"] = accountState{Index: index, Provider: "codex", Snapshot: q, NextRefresh: now.Add(time.Hour)}
	get := func(observed int64) (int, resetActionResult) {
		t.Helper()
		r := p.management(pluginapi.ManagementRequest{Method: http.MethodGet, Path: resetCreditsPath, Query: url.Values{"auth_index": {index}, "observed_at": {fmt.Sprint(observed)}}})
		var value resetActionResult
		if err := json.Unmarshal(r.Body, &value); err != nil || strings.Contains(string(r.Body), "-credit\"") || strings.Contains(string(r.Body), "private-upstream-detail") {
			t.Fatalf("unsafe check response: %s", r.Body)
		}
		return r.StatusCode, value
	}
	post := func(ticket string) resetActionResult {
		t.Helper()
		r := p.management(pluginapi.ManagementRequest{Method: http.MethodPost, Path: resetCreditsPath, Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(fmt.Sprintf(`{"ticket":%q}`, ticket))})
		var value resetActionResult
		if err := json.Unmarshal(r.Body, &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	ticket := func() string {
		t.Helper()
		status, checked := get(now.UnixMilli())
		if status != 200 || checked.Code != "ready" || checked.Count == nil || *checked.Count != 2 || checked.Ticket == "" {
			t.Fatalf("check failed: %d %+v", status, checked)
		}
		if checked.Credits == nil || len(*checked.Credits) != 5 {
			t.Fatalf("missing per-credit rows: %+v", checked.Credits)
		}
		rows := *checked.Credits
		if !rows[0].UseNext || rows[0].ExpiresAt == nil || rows[1].UseNext || rows[1].ExpiresAt != nil || rows[2].Status != "expired" || rows[3].Status != "redeemed" || rows[4].Status != "unknown" {
			t.Fatalf("wrong credit row details: %+v", rows)
		}
		return checked.Ticket
	}
	if status, _ := get(now.Add(-time.Second).UnixMilli()); status != 409 || reads.Load() != 0 {
		t.Fatal("stale account view reached the provider")
	}
	first, dupe := ticket(), ticket()
	if got := post(first).Code; got != "outcome_unknown" || posts.Load() != 1 {
		t.Fatalf("ambiguous result was replayed or misreported: %s", got)
	}
	if got := post(dupe).Code; got != "check_again" || posts.Load() != 1 {
		t.Fatal("old confirmation allowed another POST")
	}
	if st := e.states["a.json"]; !st.NextRefresh.IsZero() || st.resetRefresh != 1 || len(e.quotaWake) != 1 || st.resetConfirmation != nil {
		t.Fatal("POST did not request a quota refresh")
	}
	withdraw := ticket()
	withdrawn.Store(true)
	if code := post(withdraw).Code; code != "no_eligible_credit" || posts.Load() != 1 {
		t.Fatal("confirmation spent a different credit after the selected credit disappeared")
	}
	withdrawn.Store(false)
	changed := ticket()
	host.raw = makeCred("member-b")
	if got := post(changed).Code; got != "account_changed" || posts.Load() != 1 {
		t.Fatal("changed account reached the provider")
	}
	host.raw = makeCred(user)
	ok := "reset"
	consumeCode.Store(&ok)
	if result := post(ticket()); result.Code != "reset" || result.ConfirmedAt == nil || !result.ConfirmedAt.Equal(now) || posts.Load() != 2 {
		t.Fatalf("valid confirmed reset did not complete: %+v", result)
	}
	row := e.monitor().Accounts[0]
	if !row.ResetChecking || row.CanCheckResets {
		t.Fatal("expected confirmation without a CPA cooldown")
	}
	if status, result := get(now.UnixMilli()); status != 409 || result.Code != "reset_in_progress" {
		t.Fatal("second credit offered while waiting")
	}
}
