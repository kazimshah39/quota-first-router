package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
)

const warmupIdentityUnclear = "identity_unclear"

func warmupMemberKey(workspace, user string) string {
	sum := sha256.Sum256([]byte("codex-member\x00" + workspace + "\x00" + user))
	return hex.EncodeToString(sum[:])
}

// These claims identify a warmup target, not authorize it. The same OAuth
// token must have worked for quota polling and CPA still checks eligibility.
// Only use the access token for the selected workspace: an ID token may still
// describe the previous workspace after switching, and a file name can change.
func (c credential) warmupMemberKey() string {
	header, rest, ok := strings.Cut(c.AccessToken, ".")
	payload, sig, split := strings.Cut(rest, ".")
	if !ok || !split || header == "" || payload == "" || sig == "" || strings.Contains(sig, ".") || len(payload) > 32*1024 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	var claims struct {
		Auth struct {
			Workspace string `json:"chatgpt_account_id"`
			User      string `json:"chatgpt_user_id"`
		} `json:"https://api.openai.com/auth"`
	}
	if err != nil || json.Unmarshal(raw, &claims) != nil || claims.Auth.Workspace != c.AccountID ||
		!warmupIdentityPart(claims.Auth.Workspace) || !warmupIdentityPart(claims.Auth.User) {
		return ""
	}
	return warmupMemberKey(claims.Auth.Workspace, claims.Auth.User)
}

func warmupIdentityPart(id string) bool {
	return len(id) > 0 && len(id) <= 256 && strings.IndexFunc(id, func(r rune) bool { return r <= ' ' || r > '~' }) == -1
}
