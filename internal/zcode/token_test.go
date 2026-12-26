package zcode

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seal(t *testing.T, key []byte, plain string) string {
	t.Helper()
	b, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCM(b)
	iv := make([]byte, g.NonceSize())
	_, _ = rand.Read(iv)
	out := g.Seal(nil, iv, []byte(plain), nil)
	ct, tag := out[:len(out)-16], out[len(out)-16:]
	e := base64.RawURLEncoding.EncodeToString
	return "enc:v2:os:fp:" + e(iv) + "." + e(tag) + "." + e(ct)
}

func fixture(t *testing.T) (string, KeyLookup) {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	loc := func(uid string) string {
		return url.PathEscape(credLocationV2 + `["https://api.z.ai","zai","` + uid + `",null,1,"non-team"]`)
	}
	f := map[string]any{
		"oauth:session_revision": 3,
		credLoginToken:           seal(t, key, "LOGIN"),
		credUserInfo:             seal(t, key, `{"user_id":"u1","email":"x"}`),
		loc("other"):             seal(t, key, `{"organizationId":"oX","projectId":"pX","apiKeyId":"kX"}`),
		loc("u1"):                seal(t, key, `{"organizationId":"o1","projectId":"p 1","apiKeyId":"k1"}`),
	}
	p := filepath.Join(t.TempDir(), "credentials.json")
	b, _ := json.Marshal(f)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p, func(context.Context, string) (string, error) { return base64.RawURLEncoding.EncodeToString(key), nil }
}

func TestReadLoginAndMint(t *testing.T) {
	p, lookup := fixture(t)
	l, err := ReadLogin(context.Background(), p, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if l.Token != "LOGIN" || l.Location.APIKeyID != "k1" || l.Location.ProjectID != "p 1" {
		t.Fatalf("login = %+v", l)
	}
	exp := time.Now().Add(2 * time.Hour).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.EscapedPath() != "/api/biz/v1/organization/o1/projects/p%201/api_keys/k1/access_tokens" ||
			r.Header.Get("Authorization") != "Bearer LOGIN" {
			http.Error(w, "bad "+r.URL.EscapedPath(), 400)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["clientType"] != "zcode" {
			http.Error(w, "bad body", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{
			"enable": true, "accessToken": "TOK", "tokenType": "Bearer", "expiresIn": 7200, "expiresAt": exp}})
	}))
	defer srv.Close()
	tok, err := Mint(context.Background(), srv.Client(), srv.URL, l)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "TOK" || time.Until(tok.ExpiresAt) < time.Hour {
		t.Fatalf("token = %+v", tok)
	}
}

func TestMintErrorsHideToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/o401/"):
			w.WriteHeader(401)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"enable": false}})
		}
	}))
	defer srv.Close()
	for org, want := range map[string]string{"o401": "login expired", "o1": "disabled"} {
		_, err := Mint(context.Background(), srv.Client(), srv.URL, &Login{Token: "SECRET", Location: Location{org, "p", "k"}})
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: err = %v", org, err)
		}
	}
}

func TestCachedToken(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "a", "glm.json")
	n := 0
	mint := func(context.Context) (*Token, error) {
		n++
		return &Token{AccessToken: "T", ExpiresAt: time.Now().Add(time.Hour)}, nil
	}
	if _, cached, err := CachedToken(context.Background(), cache, false, mint); err != nil || cached {
		t.Fatal(err, cached)
	}
	if fi, _ := os.Stat(cache); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if _, cached, _ := CachedToken(context.Background(), cache, false, mint); !cached || n != 1 {
		t.Fatal("cache not reused")
	}
	if _, cached, _ := CachedToken(context.Background(), cache, true, mint); cached || n != 2 {
		t.Fatal("fresh did not mint")
	}
	b, _ := json.Marshal(Token{AccessToken: "old", ExpiresAt: time.Now().Add(time.Minute)})
	_ = os.WriteFile(cache, b, 0o600)
	if tok, _, _ := CachedToken(context.Background(), cache, false, mint); tok.AccessToken != "T" || n != 3 {
		t.Fatal("near-expiry token reused")
	}
}
