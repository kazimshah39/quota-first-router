package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"
)

const (
	codexResetCreditsURL = "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits"
	maxResetCount        = 10_000
	resetTicketLifetime  = 2 * time.Minute
	resetRequestTimeout  = 4 * time.Second
)

var errResetUnavailable = errors.New("reset_credits_unavailable")

type resetCredit struct {
	ID        string     `json:"id"`
	Type      string     `json:"reset_type"`
	Status    string     `json:"status"`
	GrantedAt time.Time  `json:"granted_at"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type resetCreditBank struct {
	Count   *int          `json:"available_count"`
	Credits []resetCredit `json:"credits"`
}

func (b resetCreditBank) selectCredit(id string, now time.Time) (best resetCredit) {
	if b.Count == nil || *b.Count <= 0 {
		return best
	}
	seen := make(map[string]bool, len(b.Credits))
	for _, c := range b.Credits {
		if c.ID != "" && seen[c.ID] {
			// A duplicated ID isn't a safe target even if one entry is available.
			return resetCredit{}
		}
		seen[c.ID] = true
	}
	for _, c := range b.Credits {
		if !warmupIdentityPart(c.ID) || (id != "" && c.ID != id) || c.Type != "codex_rate_limits" ||
			c.Status != "available" || (c.ExpiresAt != nil && !c.ExpiresAt.After(now)) {
			continue
		}
		if best.ID == "" || compareResetCredit(c, best) {
			best = c
		}
	}
	return best
}

func compareResetCredit(a, b resetCredit) bool {
	if a.ExpiresAt != nil && b.ExpiresAt == nil {
		return true
	}
	if a.ExpiresAt == nil && b.ExpiresAt != nil {
		return false
	}
	if a.ExpiresAt != nil && !a.ExpiresAt.Equal(*b.ExpiresAt) {
		return a.ExpiresAt.Before(*b.ExpiresAt)
	}
	if !a.GrantedAt.Equal(b.GrantedAt) {
		return a.GrantedAt.Before(b.GrantedAt)
	}
	return a.ID < b.ID
}

type resetCreditView struct {
	Status    string     `json:"status"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	UseNext   bool       `json:"use_next,omitempty"`
}

func (b resetCreditBank) creditViews(next string, now time.Time) []resetCreditView {
	rows := make([]resetCreditView, 0, len(b.Credits))
	for _, c := range b.Credits {
		status := "unknown"
		switch c.Status {
		case "available", "expired", "redeeming", "redeemed":
			status = c.Status
		}
		if status == "available" && c.ExpiresAt != nil && !c.ExpiresAt.After(now) {
			status = "expired"
		}
		rows = append(rows, resetCreditView{Status: status, ExpiresAt: c.ExpiresAt, UseNext: next != "" && c.ID == next})
	}
	// Show the ticketed credit first, then available credits by expiry.
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.UseNext != b.UseNext {
			return a.UseNext
		}
		if (a.Status == "available") != (b.Status == "available") {
			return a.Status == "available"
		}
		return a.ExpiresAt != nil && (b.ExpiresAt == nil || a.ExpiresAt.Before(*b.ExpiresAt))
	})
	return rows
}

type resetProvider struct {
	client   *http.Client
	endpoint string
}

func (p *resetProvider) read(ctx context.Context, c credential) (resetCreditBank, error) {
	var bank resetCreditBank
	ok := p.request(ctx, c, http.MethodGet, "", nil, &bank)
	if !ok || bank.Count == nil || *bank.Count < 0 || *bank.Count > maxResetCount || bank.Credits == nil {
		return resetCreditBank{}, errResetUnavailable
	}
	return bank, nil
}

func (p *resetProvider) redeem(ctx context.Context, c credential, member, credit string) string {
	payload, _ := json.Marshal(struct {
		CreditID string `json:"credit_id"`
		Request  string `json:"redeem_request_id"`
	}{credit, resetRequestID(member, credit)})
	var response struct {
		Code string `json:"code"`
	}
	if p.request(ctx, c, http.MethodPost, "/consume", payload, &response) {
		switch response.Code {
		case "reset", "nothing_to_reset", "no_credit", "already_redeemed":
			return response.Code
		}
	}
	return "outcome_unknown"
}

// Keep the same upstream idempotency key for one member's exact credit, even
// after a reload. Never automatically send a second POST after an uncertain result.
func resetRequestID(member, credit string) string {
	// Use the same UUID shape as the official client. The seed is bound to
	// the exact member and credit so a reload never gives it a new ID.
	h := sha256.Sum256([]byte("codex-reset\x00" + member + "\x00" + credit))
	h[6] = (h[6] & 15) | 64
	h[8] = (h[8] & 63) | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func (p *resetProvider) request(ctx context.Context, c credential, method, path string, body []byte, result any) bool {
	client, cleanup, err := codexClientForProxy(p.client, c.ProxyURL)
	if err != nil {
		return false
	}
	defer cleanup()
	ctx, cancel := context.WithTimeout(ctx, resetRequestTimeout)
	defer cancel()
	var data io.Reader
	if body != nil {
		data = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.endpoint+path, data)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+c.AccessToken)
	req.Header.Set("ChatGPT-Account-ID", c.AccountID)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "codex_cli_rs/0.76.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil // Not replayable by the transport.
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxUsageBytes+1))
	return err == nil && len(raw) <= maxUsageBytes && json.Unmarshal(raw, result) == nil
}

func newResetTicket() string {
	var secret [24]byte
	rand.Read(secret[:])
	return hex.EncodeToString(secret[:])
}
