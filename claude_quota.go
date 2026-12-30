package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const claudeUsageURL = "https://api.anthropic.com/api/oauth/usage"
const claudeUserAgent = "claude-cli/2.1.280 (external, cli)"
const claudeHeaderPrefix = "anthropic-ratelimit-unified-"

// The longest plausible distance to a reset, with slack for clock skew.
const (
	claudeFiveSpan   = 5*time.Hour + 15*time.Minute
	claudeWeeklySpan = 8 * 24 * time.Hour
)

var claudeFamilies = [...]string{"opus", "sonnet"}

type claudeCredential struct {
	Type             string `json:"type"`
	AccessToken      string `json:"access_token"`
	AccountUUID      string `json:"account_uuid"`
	Organization     string `json:"organization_uuid"`
	OrganizationType string `json:"organization_type"`
	Email            string `json:"email"`
	Disabled         bool   `json:"disabled"`
	ProxyURL         string `json:"proxy_url"`
	BaseURL          string `json:"base_url"`
}

// member identifies the subscription across token refreshes. It is empty when
// the file does not prove which account it belongs to.
func (c claudeCredential) member() string {
	if c.AccountUUID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("claude-member\x00" + c.AccountUUID + "\x00" + c.Organization))
	return hex.EncodeToString(sum[:])
}

// identity decides whether a reading still belongs to this login. Without an
// account ID, only the exact token can.
func (c claudeCredential) identity() string {
	if member := c.member(); member != "" {
		return member
	}
	sum := sha256.Sum256([]byte("claude-token\x00" + c.AccessToken))
	return "token:" + hex.EncodeToString(sum[:])
}

func claudePlan(organizationType string) string {
	switch plan := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(organizationType)), "claude_"); plan {
	case "pro", "max", "team", "enterprise":
		return plan
	default:
		return ""
	}
}

// One window as a single source reported it. used is 0-100.
type claudeSample struct {
	used     float64
	reset    time.Time
	rejected bool
}

type claudeReading struct {
	five, weekly *claudeSample
	// Poll only: per-family weekly limits, keyed by family name.
	families map[string]claudeSample
}

func parseClaudeUsage(raw []byte, now time.Time) (claudeReading, error) {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return claudeReading{}, errors.New("invalid_quota_json")
	}
	r := claudeReading{
		five:     parseClaudeUsageWindow(doc["five_hour"], now, claudeFiveSpan),
		weekly:   parseClaudeUsageWindow(doc["seven_day"], now, claudeWeeklySpan),
		families: map[string]claudeSample{},
	}
	if r.five == nil && r.weekly == nil {
		return claudeReading{}, errors.New("invalid_claude_usage")
	}
	for _, family := range claudeFamilies {
		if s := parseClaudeUsageWindow(doc["seven_day_"+family], now, claudeWeeklySpan); s != nil {
			r.families[family] = *s
		}
	}
	return r, nil
}

// A window with any implausible value is ignored as a whole.
func parseClaudeUsageWindow(value any, now time.Time, span time.Duration) *claudeSample {
	m, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	used, ok := m["utilization"].(float64)
	if !ok || math.IsNaN(used) || used < 0 || used > 200 {
		return nil
	}
	s := &claudeSample{used: min(used, 100)}
	switch reset := m["resets_at"].(type) {
	case nil:
	case string:
		end, err := time.Parse(time.RFC3339, reset)
		if err != nil || !end.After(now) || end.After(now.Add(span)) {
			return nil
		}
		s.reset = end.UTC()
	default:
		return nil
	}
	return s
}

// parseClaudeHeaders reads only the unified rate-limit headers. blocked holds
// rejections that apply to the requested model alone.
func parseClaudeHeaders(headers http.Header, now time.Time) (r claudeReading, blocked []claudeSample) {
	values := map[string]string{}
	for name, v := range headers {
		lower := strings.ToLower(name)
		if rest, ok := strings.CutPrefix(lower, claudeHeaderPrefix); ok && len(v) > 0 {
			values[rest] = strings.TrimSpace(v[0])
		}
	}
	window := func(name string, span time.Duration) *claudeSample {
		s := &claudeSample{rejected: strings.EqualFold(values[name+"-status"], "rejected")}
		hasUsed := false
		if raw, ok := values[name+"-utilization"]; ok {
			used, err := strconv.ParseFloat(raw, 64)
			// A fraction; slightly over 1 is possible once used up.
			if err == nil && !math.IsNaN(used) && used >= 0 && used <= 2 {
				s.used, hasUsed = min(used, 1)*100, true
			}
		}
		if raw, ok := values[name+"-reset"]; ok {
			seconds, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return nil
			}
			end := time.Unix(seconds, 0).UTC()
			if !end.After(now) || end.After(now.Add(span)) {
				return nil
			}
			s.reset = end
		}
		if s.rejected {
			s.used = 100
			return s
		}
		if !hasUsed || s.reset.IsZero() {
			return nil
		}
		return s
	}
	r.five = window("5h", claudeFiveSpan)
	r.weekly = window("7d", claudeWeeklySpan)
	for key := range values {
		name, ok := strings.CutSuffix(key, "-status")
		if !ok || !strings.HasPrefix(name, "7d_") {
			continue
		}
		if s := window(name, claudeWeeklySpan); s != nil && s.rejected {
			blocked = append(blocked, *s)
		}
	}
	return r, blocked
}

type claudeFetcher interface {
	Fetch(context.Context, claudeCredential) ([]byte, error)
}

type httpClaudeFetcher struct {
	client   *http.Client
	endpoint string
}

func (f *httpClaudeFetcher) Fetch(ctx context.Context, c claudeCredential) ([]byte, error) {
	if c.Type != claudeProvider || c.Disabled || strings.TrimSpace(c.AccessToken) == "" {
		return nil, errors.New("ineligible_credential")
	}
	if c.BaseURL != "" {
		return nil, errors.New("custom_base_url_unsupported")
	}
	client, cleanup, err := codexClientForProxy(f.client, c.ProxyURL)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.endpoint, nil)
	if err != nil {
		return nil, errors.New("quota_request_failed")
	}
	req.Header.Set("Authorization", "Bearer "+c.AccessToken)
	req.Header.Set("Anthropic-Beta", "oauth-2025-04-20")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", claudeUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("quota_transport_failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, &quotaError{code: fmt.Sprintf("quota_http_%d", resp.StatusCode), retryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now())}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUsageBytes+1))
	if err != nil || len(body) > maxUsageBytes {
		return nil, errors.New("invalid_quota_body")
	}
	return body, nil
}
