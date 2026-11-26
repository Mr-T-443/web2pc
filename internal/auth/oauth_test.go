package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestOAuthPKCEAndTokens(t *testing.T) {
	mgr := NewManager(t.TempDir(), "master-secret", func(r *http.Request) string { return "https://demo.trycloudflare.com" })
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"redirect_uris":["http://127.0.0.1:8080/cb"],"token_endpoint_auth_method":"none"}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register status=%d body=%s", rec.Code, rec.Body.String())
	}
	var regResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &regResp)
	cid := regResp["client_id"].(string)

	verifier := "super-secret-verifier-1234567890"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authURL := "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(cid) +
		"&redirect_uri=" + url.QueryEscape("http://127.0.0.1:8080/cb") +
		"&code_challenge=" + url.QueryEscape(challenge) + "&code_challenge_method=S256"
	req = httptest.NewRequest(http.MethodGet, authURL, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("authorize status=%d", rec.Code)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	code := loc.Query().Get("code")

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {cid},
		"redirect_uri":  {"http://127.0.0.1:8080/cb"},
		"code_verifier": {verifier},
	}
	req = httptest.NewRequest(http.MethodPost, "/oauth/token", bytes.NewBufferString(form.Encode()))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("token status=%d body=%s", rec.Code, rec.Body.String())
	}
	var tokResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &tokResp)
	at := tokResp["access_token"].(string)

	authed := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	authed.Header.Set("Authorization", "Bearer "+at)
	if !mgr.Authorized(authed, "") || !mgr.Authorized(httptest.NewRequest(http.MethodGet, "/mcp", nil), "master-secret") {
		t.Fatal("expected valid tokens to authorize")
	}
	if mgr.Authorized(httptest.NewRequest(http.MethodGet, "/mcp", nil), "bad") {
		t.Fatal("expected bad token rejected")
	}
}
