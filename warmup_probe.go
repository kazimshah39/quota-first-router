package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const warmupResponsesURL = "https://chatgpt.com/backend-api/codex/responses"
const warmupCodexVersion = "0.166.0"

// Send without CPA's inference-verification health updates. The upstream
// identity and network policy match the credential used for quota polling.
type warmupProbe struct {
	client   *http.Client
	endpoint string
}

func newWarmupProbe() warmupProbe {
	return warmupProbe{client: newHTTPFetcher().client, endpoint: warmupResponsesURL}
}

// Once Do starts, even an error or explicit refusal may have reached the provider.
func (p warmupProbe) send(ctx context.Context, c credential, model string) (outcome string, mayHaveSent bool) {
	client, cleanup, err := codexClientForProxy(p.client, c.ProxyURL)
	if err != nil {
		return "refused", false
	}
	defer cleanup()
	body, _ := json.Marshal(map[string]any{
		"model": model, "input": []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "ping"}}}},
		"instructions": "Reply only with OK.", "tools": []any{}, "stream": true, "store": false,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return "refused", false
	}
	req.Header.Set("Authorization", "Bearer "+c.AccessToken)
	req.Header.Set("ChatGPT-Account-ID", c.AccountID)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", "codex_cli_rs/"+warmupCodexVersion)
	req.Header.Set("Version", warmupCodexVersion)
	req.Header.Set("Originator", "codex_cli_rs")
	if ctx.Err() != nil {
		return "unknown", false
	}
	resp, err := client.Do(req)
	if err != nil {
		return "unknown", true
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout {
		return "refused", true
	}
	if resp.StatusCode != http.StatusOK {
		return "unknown", true
	}
	read := bufio.NewScanner(io.LimitReader(resp.Body, warmupHTTPMax))
	read.Buffer(make([]byte, 4096), maxUsageBytes)
	for read.Scan() {
		line, ok := strings.CutPrefix(read.Text(), "data:")
		if !ok {
			continue
		}
		var event struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &event) != nil {
			continue
		}
		switch event.Type {
		case "response.completed":
			return "sent", true // Only subsequent quota evidence confirms the timer.
		case "response.failed", "response.incomplete", "error":
			return "not_confirmed", true // Do not replay an explicit stream result.
		}
	}
	return "unknown", true
}

func (e *engine) warmupCredential(c warmupCandidate) (credential, string) {
	raw, err := e.host.Get(c.index)
	var cred credential
	if err != nil || json.Unmarshal(raw, &cred) != nil || cred.Type != "codex" || cred.Disabled || cred.BaseURL != "" ||
		strings.TrimSpace(cred.AccessToken) == "" {
		return credential{}, "credential_unavailable"
	}
	if cred.warmupMemberKey() != c.key {
		return credential{}, warmupIdentityUnclear
	}
	if cred.ProxyURL == "" {
		cred.ProxyURL = e.cfg.ProxyURL
	}
	return cred, ""
}
