package zcode

// Coding-plan project tokens, minted the way the ZCode desktop app does (T-0274).
//
// ~/.zcode/v2/credentials.json holds no static Z.ai API key. It holds the Z.ai
// business login token and, per account, a project-key location
// {organizationId, projectId, apiKeyId}. The app trades those for a
// short-lived bearer token with
//
//	POST https://api.z.ai/api/biz/v1/organization/{org}/projects/{proj}/api_keys/{apiKeyId}/access_tokens
//
// and calls the GLM coding plan with it. Values are AES-256-GCM sealed
// ("enc:v2:os:<fp>:<iv>.<tag>.<ct>", base64url); the 32-byte key sits in the
// Secret Service under service "ZCode Credential Encryption", account = sha256
// hex of the file's absolute path. Nothing here prints or logs a secret.

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ZaiOrigin is the Z.ai API origin the desktop app mints against.
const ZaiOrigin = "https://api.z.ai"

// TokenClientVersion is sent as clientVersion (the ZCode app version the flow was read from).
const TokenClientVersion = "4.2.1"

// Credential keys inside credentials.json.
const (
	credLoginToken = "oauth:zai:access_token"
	credUserInfo   = "oauth:zai:user_info"
	credLocationV2 = "project-key-location:v2:"
)

// KeyLookup returns the base64url AES key for a credentials file (Secret Service by default).
type KeyLookup func(ctx context.Context, account string) (string, error)

// SecretToolLookup reads the key with secret-tool (libsecret).
func SecretToolLookup(ctx context.Context, account string) (string, error) {
	out, err := exec.CommandContext(ctx, "secret-tool", "lookup", "service", "ZCode Credential Encryption", "username", account).Output()
	if err != nil {
		return "", fmt.Errorf("secret-tool lookup (ZCode Credential Encryption): %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// CredentialsPath is ~/.zcode/v2/credentials.json.
func CredentialsPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".zcode", "v2", "credentials.json")
}

// Location is a project-key location of the coding plan.
type Location struct {
	OrganizationID string `json:"organizationId"`
	ProjectID      string `json:"projectId"`
	APIKeyID       string `json:"apiKeyId"`
}

// Login is what minting needs from the desktop app's credentials.
type Login struct {
	Token    string // business login token (bearer for /api/biz)
	UserID   string
	Location Location
}

// ReadLogin decrypts credentials.json in memory and picks the v2 location of the logged-in user.
func ReadLogin(ctx context.Context, path string, lookup KeyLookup) (*Login, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	var file map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", abs, err)
	}
	sum := sha256.Sum256([]byte(abs))
	k64, err := lookup(ctx, hex.EncodeToString(sum[:]))
	if err != nil {
		return nil, err
	}
	key, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(k64, "="))
	if err != nil || len(key) != 32 {
		return nil, errors.New("zcode credential key: not a 32-byte base64url key")
	}
	block, _ := aes.NewCipher(key)
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	open := func(k string) (string, error) {
		v, _ := file[k].(string)
		if !strings.HasPrefix(v, "enc:v2:os:") {
			return v, nil
		}
		body := v[strings.LastIndex(v, ":")+1:]
		parts := strings.Split(body, ".")
		if len(parts) != 3 {
			return "", fmt.Errorf("credential %q: bad sealed format", k)
		}
		var b [3][]byte
		for i, p := range parts {
			if b[i], err = base64.RawURLEncoding.DecodeString(p); err != nil {
				return "", fmt.Errorf("credential %q: %w", k, err)
			}
		}
		g := gcm
		if len(b[0]) != gcm.NonceSize() {
			if g, err = cipher.NewGCMWithNonceSize(block, len(b[0])); err != nil {
				return "", err
			}
		}
		pt, err := g.Open(nil, b[0], append(b[2], b[1]...), nil)
		if err != nil {
			return "", fmt.Errorf("credential %q: decrypt failed (wrong key?)", k)
		}
		return string(pt), nil
	}
	l := &Login{}
	if l.Token, err = open(credLoginToken); err != nil {
		return nil, err
	}
	l.Token = strings.TrimSpace(strings.TrimPrefix(l.Token, "Bearer "))
	if l.Token == "" {
		return nil, errors.New("not logged in to ZCode (no Z.ai login token); log in in the desktop app")
	}
	ui, err := open(credUserInfo)
	if err != nil {
		return nil, err
	}
	var info struct {
		UserID json.RawMessage `json:"user_id"`
	}
	_ = json.Unmarshal([]byte(ui), &info)
	l.UserID = strings.Trim(string(info.UserID), `"`)
	for name := range file {
		dec, _ := url.PathUnescape(name)
		if !strings.HasPrefix(dec, credLocationV2) {
			continue
		}
		var scope []any
		if json.Unmarshal([]byte(dec[len(credLocationV2):]), &scope) != nil || len(scope) < 3 || fmt.Sprint(scope[2]) != l.UserID {
			continue
		}
		v, err := open(name)
		if err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(v), &l.Location) == nil && l.Location.APIKeyID != "" {
			return l, nil
		}
	}
	return nil, errors.New("no coding-plan project key for the logged-in user; open a GLM chat in the ZCode app once")
}

// Token is a minted coding-plan bearer token.
type Token struct {
	AccessToken string    `json:"accessToken"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// Mint trades the login for a fresh project token.
func Mint(ctx context.Context, hc *http.Client, origin string, l *Login) (*Token, error) {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	u := fmt.Sprintf("%s/api/biz/v1/organization/%s/projects/%s/api_keys/%s/access_tokens", strings.TrimRight(origin, "/"),
		url.PathEscape(l.Location.OrganizationID), url.PathEscape(l.Location.ProjectID), url.PathEscape(l.Location.APIKeyID))
	body, _ := json.Marshal(map[string]string{"clientType": "zcode", "clientVersion": TokenClientVersion})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+l.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mint project token: %w", err)
	}
	defer resp.Body.Close()
	var r struct {
		Code json.RawMessage `json:"code"`
		Msg  string          `json:"msg"`
		Data *struct {
			Enable      *bool   `json:"enable"`
			AccessToken string  `json:"accessToken"`
			ExpiresIn   float64 `json:"expiresIn"`
			ExpiresAt   float64 `json:"expiresAt"`
		} `json:"data"`
	}
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&r); err != nil || resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return nil, errors.New("mint project token: HTTP 401, the ZCode login expired; log in again in the desktop app")
		case http.StatusNotFound:
			return nil, errors.New("mint project token: HTTP 404, the project key is gone; open a GLM chat in the ZCode app once")
		}
		return nil, fmt.Errorf("mint project token: HTTP %d (%s)", resp.StatusCode, clipMsg(r.Msg))
	}
	if c := strings.Trim(string(r.Code), `"`); c != "" && c != "0" && c != "200" {
		return nil, fmt.Errorf("mint project token: code %s (%s)", c, clipMsg(r.Msg))
	}
	if r.Data == nil || (r.Data.Enable != nil && !*r.Data.Enable) {
		return nil, errors.New("mint project token: the coding plan is disabled for this project")
	}
	if r.Data.AccessToken == "" || r.Data.ExpiresIn <= 0 {
		return nil, errors.New("mint project token: invalid response")
	}
	exp := time.Now().Add(time.Duration(r.Data.ExpiresIn * float64(time.Second)))
	if r.Data.ExpiresAt > 0 {
		at := r.Data.ExpiresAt
		if at > 1e12 { // milliseconds
			at /= 1000
		}
		if t := time.Unix(int64(at), 0); t.Before(exp) {
			exp = t
		}
	}
	return &Token{AccessToken: strings.TrimSpace(r.Data.AccessToken), ExpiresAt: exp}, nil
}

func clipMsg(s string) string {
	if len(s) > 120 {
		return s[:120] + "…"
	}
	return s
}

// TokenCachePath is $XDG_RUNTIME_DIR/agentic/zcode-glm.json (tmpfs, per user).
func TokenCachePath() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("agentic-%d", os.Getuid()))
	}
	return filepath.Join(dir, "agentic", "zcode-glm.json")
}

// TokenMargin is how long before expiry a cached token is replaced.
const TokenMargin = 5 * time.Minute

// CachedToken returns a cached token valid for at least TokenMargin, else mints and caches a new one.
// fresh=true always mints.
func CachedToken(ctx context.Context, cache string, fresh bool, mint func(context.Context) (*Token, error)) (*Token, bool, error) {
	if !fresh {
		if b, err := os.ReadFile(cache); err == nil {
			var t Token
			if json.Unmarshal(b, &t) == nil && t.AccessToken != "" && time.Until(t.ExpiresAt) > TokenMargin {
				return &t, true, nil
			}
		}
	}
	t, err := mint(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o700); err != nil {
		return t, false, err
	}
	b, _ := json.Marshal(t)
	tmp := cache + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return t, false, err
	}
	return t, false, os.Rename(tmp, cache)
}
