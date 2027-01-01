package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const warmupKeyFile = "cpa-management.key"
const warmupAuthFiles = "/v0/management/auth-files"
const warmupPriorityPath = "/v8/management/routing/warmup-priority"
const warmupPriorityLimit = 3 * time.Second

const warmupHTTPMax = 8 * 1024 * 1024

var errWarmupTransport = errors.New("warmup_cpa_unavailable")
var errRoutingUnsupported = errors.New("routing_observation_unsupported")

type warmupPinnedAccount struct{ name, index string }

type warmupCPA struct {
	client   *http.Client
	endpoint string
	key      string

	routingMu          sync.Mutex
	routingPending     chan struct{}
	routingUnsupported bool
	routingSupported   bool
}

// Open existing CPA connection settings without starting warmup or opening its ledger.
func openCPAConnection(cfg config) *warmupCPA {
	if !validWarmupEndpoint(cfg.WarmupEndpoint) || !filepath.IsAbs(cfg.WarmupDirectory) {
		return nil
	}
	info, err := os.Lstat(cfg.WarmupDirectory)
	if err != nil || !info.IsDir() || !warmupPrivateMode(info.Mode(), true) {
		return nil
	}
	root, err := os.OpenRoot(cfg.WarmupDirectory)
	if err != nil {
		return nil
	}
	defer root.Close()
	cpa, _ := newWarmupCPA(cfg.WarmupEndpoint, root)
	return cpa
}

func newWarmupCPA(endpoint string, root *os.Root) (*warmupCPA, error) {
	if !validWarmupEndpoint(endpoint) {
		return nil, errWarmupTransport
	}
	file, err := openWarmupRegular(root, warmupKeyFile)
	if err != nil {
		return nil, errWarmupTransport
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 1025))
	key := strings.TrimSpace(string(raw))
	if err != nil || len(raw) > 1024 || len(key) == 0 || strings.IndexFunc(key, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
		return nil, errWarmupTransport
	}
	tr := &http.Transport{MaxIdleConns: 1, MaxIdleConnsPerHost: 1, MaxConnsPerHost: 1, MaxResponseHeaderBytes: 64 * 1024}
	return &warmupCPA{endpoint: endpoint, key: key, client: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *warmupCPA) get(ctx context.Context, path string, result any) error {
	return c.request(ctx, http.MethodGet, path, nil, result)
}

func (c *warmupCPA) request(ctx context.Context, method, path string, body []byte, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return errWarmupTransport
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return errWarmupTransport
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if method == http.MethodPost && path == codexRoutingPath && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed) {
			return errRoutingUnsupported
		}
		return errWarmupTransport
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, warmupHTTPMax+1))
	if err != nil || len(raw) > warmupHTTPMax || json.Unmarshal(raw, result) != nil {
		return errWarmupTransport
	}
	return nil
}

type cpaCooldown struct {
	Scope      string    `json:"scope"`
	Model      string    `json:"model_key"`
	Reason     string    `json:"reason"`
	RetryAt    time.Time `json:"retry_at"`
	HTTPStatus int       `json:"http_status"`
	Backoff    int       `json:"backoff_level"`
}

type cpaAccount struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Index       string         `json:"auth_index"`
	Provider    string         `json:"provider"`
	AccountType string         `json:"account_type"`
	Disabled    *bool          `json:"disabled"`
	Unavailable *bool          `json:"unavailable"`
	RuntimeOnly *bool          `json:"runtime_only"`
	Status      string         `json:"status"`
	Cooldowns   *[]cpaCooldown `json:"cooldowns"`
}

func (r cpaAccount) localCodex() bool {
	return r.Provider == "codex" && r.AccountType == "oauth" && r.Disabled != nil && !*r.Disabled &&
		r.Unavailable != nil && r.RuntimeOnly != nil && !*r.RuntimeOnly && r.Cooldowns != nil
}

func (c *warmupCPA) account(ctx context.Context, a warmupPinnedAccount) (cpaAccount, error) {
	var files struct {
		Files []cpaAccount `json:"files"`
	}
	if err := c.get(ctx, warmupAuthFiles, &files); err != nil {
		return cpaAccount{}, err
	}
	var selected cpaAccount
	for _, r := range files.Files {
		if r.Index != a.index {
			continue
		}
		if selected.Index != "" || r.Name != a.name {
			return cpaAccount{}, nil
		}
		selected = r
	}
	return selected, nil
}

func (c *warmupCPA) eligible(ctx context.Context, a warmupPinnedAccount, model string, now time.Time) (string, time.Time, error) {
	r, err := c.account(ctx, a)
	if err != nil {
		return "cpa_unavailable", time.Time{}, err
	}
	if !r.localCodex() || r.Status != "active" || *r.Unavailable || len(*r.Cooldowns) != 0 {
		if r.localCodex() && (r.Status == "active" || r.Status == "error") {
			var retry time.Time
			for _, d := range *r.Cooldowns {
				if (d.Scope == "credential" && d.Model == "" || d.Scope == "model" && strings.EqualFold(d.Model, model)) && d.RetryAt.After(retry) {
					retry = d.RetryAt
				}
			}
			if retry.After(now) {
				return "account_cooldown", retry, nil
			}
		}
		return "credential_unavailable", time.Time{}, nil
	}
	var supported struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := c.get(ctx, warmupAuthFiles+"/models?"+url.Values{"name": {a.name}}.Encode(), &supported); err != nil {
		return "cpa_unavailable", time.Time{}, err
	}
	for _, registered := range supported.Models {
		if registered.ID == model {
			return "", time.Time{}, nil
		}
	}
	return "model_unavailable", time.Time{}, nil
}

type warmupHandoffRequest struct {
	Action      string `json:"action"`
	Grant       string `json:"grant,omitempty"`
	ID          string `json:"auth_id,omitempty"`
	Index       string `json:"auth_index,omitempty"`
	Member      string `json:"member,omitempty"`
	Model       string `json:"model,omitempty"`
	TokenDigest string `json:"token_digest,omitempty"`
}

func (c *warmupCPA) handoff(ctx context.Context, request warmupHandoffRequest) (string, string) {
	var reply struct {
		Code  string `json:"code"`
		Grant string `json:"grant"`
	}
	body, err := json.Marshal(request)
	if err != nil || c.request(ctx, http.MethodPost, warmupPriorityPath, body, &reply) != nil {
		return "unavailable", ""
	}
	return reply.Code, reply.Grant
}

func (c *warmupCPA) acquire(ctx context.Context, a warmupCandidate, cred credential, model string) (string, string) {
	digest := sha256.Sum256([]byte(cred.AccessToken))
	return c.handoff(ctx, warmupHandoffRequest{Action: "acquire", ID: a.id, Index: a.index, Member: a.key, Model: model, TokenDigest: hex.EncodeToString(digest[:])})
}
