package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
)

type oauthClient struct {
	SecretHash   string   `json:"secret_hash"`
	RedirectURIs []string `json:"redirect_uris"`
	AuthMethod   string   `json:"auth_method"`
	CreatedAt    int64    `json:"created_at"`
}

type oauthToken struct {
	Type      string `json:"type"`
	ClientID  string `json:"client_id"`
	Exp       int64  `json:"exp"`
	CreatedAt int64  `json:"created_at"`
}

type oauthCode struct {
	Exp         int64
	Challenge   string
	Method      string
	ClientID    string
	RedirectURI string
}

type Manager struct {
	mu          sync.RWMutex
	masterToken string
	adminSecret string
	clientsFile string
	tokensFile  string
	clients     map[string]oauthClient
	tokens      map[string]oauthToken
	codes       map[string]oauthCode
	sseTokens   map[string]string
	regHits     []time.Time
	baseURLFn   func(*http.Request) string
}

func NewManager(homeDir, masterToken string, baseURLFn func(*http.Request) string) *Manager {
	m := &Manager{
		masterToken: masterToken,
		adminSecret: randHex(32),
		clientsFile: filepath.Join(homeDir, "oauth-clients.json"),
		tokensFile:  filepath.Join(homeDir, "oauth-tokens.json"),
		clients:     make(map[string]oauthClient),
		tokens:      make(map[string]oauthToken),
		codes:       make(map[string]oauthCode),
		sseTokens:   make(map[string]string),
		baseURLFn:   baseURLFn,
	}
	if b, err := os.ReadFile(m.clientsFile); err == nil {
		_ = json.Unmarshal(b, &m.clients)
	}
	if b, err := os.ReadFile(m.tokensFile); err == nil {
		_ = json.Unmarshal(b, &m.tokens)
	}
	return m
}

func (m *Manager) AdminSecret() string { return m.adminSecret }

func (m *Manager) CheckAdmin(given string) bool {
	return SafeEqual(given, m.adminSecret)
}

func (m *Manager) RegisterSSEToken(sessionID string) string {
	tok := randHex(16)
	m.mu.Lock()
	m.sseTokens[sessionID] = tok
	m.mu.Unlock()
	return tok
}

func (m *Manager) RemoveSSEToken(sessionID string) {
	m.mu.Lock()
	delete(m.sseTokens, sessionID)
	m.mu.Unlock()
}

// VerifyToken validates a bearer/path/query token and satisfies go-sdk's TokenVerifier.
func (m *Manager) VerifyToken(_ context.Context, token string, r *http.Request) (*sdkauth.TokenInfo, error) {
	if !m.ValidToken(r, token) {
		return nil, sdkauth.ErrInvalidToken
	}
	return &sdkauth.TokenInfo{
		Scopes:     []string{"mcp"},
		Expiration: time.Now().Add(24 * time.Hour),
	}, nil
}

func (m *Manager) ValidToken(r *http.Request, given string) bool {
	if m.masterToken == "" || given == "" {
		return false
	}
	if SafeEqual(given, m.masterToken) || m.validSSEToken(r, given) {
		return true
	}
	hash := sha256Hex(given)
	m.mu.RLock()
	rec, ok := m.tokens[hash]
	m.mu.RUnlock()
	return ok && rec.Type == "access" && (rec.Exp == 0 || rec.Exp > time.Now().UnixMilli())
}

func (m *Manager) validSSEToken(r *http.Request, given string) bool {
	if r == nil {
		return false
	}
	sid := r.URL.Query().Get("sessionId")
	if sid == "" {
		return false
	}
	m.mu.RLock()
	expected := m.sseTokens[sid]
	m.mu.RUnlock()
	return expected != "" && SafeEqual(given, expected)
}

func (m *Manager) Authorized(r *http.Request, pathToken string) bool {
	return m.ValidToken(r, ExtractToken(r, pathToken))
}

func (m *Manager) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", m.handleAuthServerMeta)
	mux.HandleFunc("GET /.well-known/openid-configuration", m.handleAuthServerMeta)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", m.handleProtectedResource)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/", m.handleProtectedResource)
	mux.HandleFunc("POST /oauth/register", m.handleRegister)
	mux.HandleFunc("GET /oauth/authorize", m.handleAuthorize)
	mux.HandleFunc("POST /oauth/token", m.handleToken)
}

func (m *Manager) handleAuthServerMeta(w http.ResponseWriter, r *http.Request) {
	base := m.baseURLFn(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/oauth/authorize",
		"token_endpoint":                        base + "/oauth/token",
		"registration_endpoint":                 base + "/oauth/register",
		"scopes_supported":                      []string{"mcp", "mcp:read", "mcp:write"},
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256", "plain"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_post", "client_secret_basic", "none"},
	})
}

func (m *Manager) handleProtectedResource(w http.ResponseWriter, r *http.Request) {
	base := m.baseURLFn(r)
	suffix := strings.TrimPrefix(r.URL.Path, "/.well-known/oauth-protected-resource")
	if suffix == "" || suffix == "/" {
		suffix = "/mcp"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 base + suffix,
		"authorization_servers":    []string{base},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{"mcp"},
	})
}

func (m *Manager) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !m.allowRegisterRate() {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	var meta struct {
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	_ = json.Unmarshal(body, &meta)

	validURIs := filterValidURIs(meta.RedirectURIs)
	if len(meta.RedirectURIs) > 0 && len(validURIs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
		return
	}
	authMethod := normalizeAuthMethod(meta.TokenEndpointAuthMethod)
	clientID := "mcp_" + randHex(16)
	secret, secretHash := generateSecret(authMethod)

	m.mu.Lock()
	m.clients[clientID] = oauthClient{
		SecretHash:   secretHash,
		RedirectURIs: validURIs,
		AuthMethod:   authMethod,
		CreatedAt:    time.Now().UnixMilli(),
	}
	m.mu.Unlock()
	m.persistAsync()

	resp := map[string]any{
		"client_id":                  clientID,
		"client_id_issued_at":        time.Now().Unix(),
		"client_secret_expires_at":   0,
		"redirect_uris":              validURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": authMethod,
		"scope":                      "mcp",
	}
	if secret != "" {
		resp["client_secret"] = secret
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (m *Manager) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirectURI := q.Get("redirect_uri")
	if redirectURI == "" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "authorized"})
		return
	}
	clientID := q.Get("client_id")
	m.mu.RLock()
	client, ok := m.clients[clientID]
	m.mu.RUnlock()
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client"})
		return
	}
	if errCode, errDesc := validateAuthorizeParams(q, client, redirectURI); errCode != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errCode, "error_description": errDesc})
		return
	}
	code := m.issueAuthCode(clientID, redirectURI, q.Get("code_challenge"), q.Get("code_challenge_method"))
	target, err := buildRedirectTarget(redirectURI, code, q.Get("state"), m.baseURLFn(r))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (m *Manager) handleToken(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	form, _ := url.ParseQuery(string(body))
	clientID, secret := extractClientCreds(r, form)
	grantType := form.Get("grant_type")
	if grantType == "" {
		grantType = "authorization_code"
	}
	if grantType == "refresh_token" {
		m.handleRefreshGrant(w, form.Get("refresh_token"), secret)
		return
	}
	m.handleCodeGrant(w, form, clientID, secret)
}

func (m *Manager) handleRefreshGrant(w http.ResponseWriter, rt, secret string) {
	if rt != "" && SafeEqual(rt, m.masterToken) {
		writeJSON(w, http.StatusOK, m.mintTokens("legacy", rt))
		return
	}
	m.mu.RLock()
	rec, ok := m.tokens[sha256Hex(rt)]
	client, hasClient := m.clients[rec.ClientID]
	m.mu.RUnlock()
	if !ok || rec.Type != "refresh" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_grant"})
		return
	}
	if hasClient && client.AuthMethod != "none" && !SafeEqual(sha256Hex(secret), client.SecretHash) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	}
	writeJSON(w, http.StatusOK, m.mintTokens(rec.ClientID, rt))
}

func (m *Manager) handleCodeGrant(w http.ResponseWriter, form url.Values, clientID, secret string) {
	code := form.Get("code")
	m.mu.Lock()
	rec, ok := m.codes[code]
	delete(m.codes, code)
	client, hasClient := m.clients[rec.ClientID]
	m.mu.Unlock()

	if errCode := validateCodeGrant(ok, rec, form, clientID); errCode != "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": errCode})
		return
	}
	if hasClient && client.AuthMethod != "none" && !SafeEqual(sha256Hex(secret), client.SecretHash) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	}
	writeJSON(w, http.StatusOK, m.mintTokens(rec.ClientID, ""))
}

func validateCodeGrant(ok bool, rec oauthCode, form url.Values, clientID string) string {
	if !ok || rec.Exp < time.Now().UnixMilli() {
		return "invalid_grant"
	}
	if clientID != "" && rec.ClientID != clientID {
		return "invalid_grant"
	}
	if ru := form.Get("redirect_uri"); ru != "" && rec.RedirectURI != "" && ru != rec.RedirectURI {
		return "invalid_grant"
	}
	if !verifyPKCE(rec, form.Get("code_verifier")) {
		return "invalid_client"
	}
	return ""
}

func (m *Manager) issueAuthCode(clientID, redirectURI, challenge, method string) string {
	if method == "" {
		method = "S256"
	}
	code := randHex(32)
	m.mu.Lock()
	m.codes[code] = oauthCode{
		Exp:         time.Now().Add(10 * time.Minute).UnixMilli(),
		Challenge:   challenge,
		Method:      method,
		ClientID:    clientID,
		RedirectURI: redirectURI,
	}
	m.mu.Unlock()
	return code
}

func (m *Manager) mintTokens(clientID, keepRefresh string) map[string]any {
	now := time.Now().UnixMilli()
	access := "w2p_at_" + randHex(32)
	refresh := keepRefresh

	m.mu.Lock()
	m.tokens[sha256Hex(access)] = oauthToken{Type: "access", ClientID: clientID, Exp: now + 86400_000, CreatedAt: now}
	if refresh == "" {
		refresh = "w2p_rt_" + randHex(32)
		m.tokens[sha256Hex(refresh)] = oauthToken{Type: "refresh", ClientID: clientID, Exp: 0, CreatedAt: now}
	}
	m.mu.Unlock()
	m.persistAsync()

	return map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    86400,
		"refresh_token": refresh,
		"scope":         "mcp",
	}
}

func (m *Manager) allowRegisterRate() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := time.Now().Add(-time.Minute)
	n := 0
	for _, t := range m.regHits {
		if t.After(cutoff) {
			m.regHits[n] = t
			n++
		}
	}
	m.regHits = m.regHits[:n]
	if len(m.regHits) >= 20 {
		return false
	}
	m.regHits = append(m.regHits, time.Now())
	return true
}

func (m *Manager) persistAsync() {
	m.mu.RLock()
	cBytes, _ := json.Marshal(m.clients)
	tBytes, _ := json.Marshal(m.tokens)
	m.mu.RUnlock()
	go func() {
		_ = atomicWrite0600(m.clientsFile, cBytes)
		_ = atomicWrite0600(m.tokensFile, tBytes)
	}()
}

func atomicWrite0600(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".w2p-oauth-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	_ = tmp.Chmod(0o600)
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

func ExtractToken(r *http.Request, pathToken string) string {
	if r != nil {
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			return strings.TrimPrefix(h, "Bearer ")
		}
		if h := r.Header.Get("x-web2pc-token"); h != "" {
			return h
		}
		if q := r.URL.Query().Get("token"); q != "" {
			return q
		}
	}
	return pathToken
}

func filterValidURIs(uris []string) []string {
	var valid []string
	for _, u := range uris {
		if validRedirectURI(u) {
			valid = append(valid, u)
		}
	}
	return valid
}

func normalizeAuthMethod(raw string) string {
	if raw == "none" || raw == "client_secret_basic" {
		return raw
	}
	return "client_secret_post"
}

func generateSecret(method string) (string, string) {
	if method == "none" {
		return "", ""
	}
	s := randHex(32)
	return s, sha256Hex(s)
}

func validateAuthorizeParams(q url.Values, client oauthClient, redirectURI string) (string, string) {
	if q.Get("response_type") != "code" {
		return "unsupported_response_type", "response_type must be code"
	}
	if q.Get("code_challenge") == "" && client.AuthMethod == "none" {
		return "invalid_request", "PKCE required"
	}
	uriOK := validRedirectURI(redirectURI)
	if len(client.RedirectURIs) > 0 {
		uriOK = slices.Contains(client.RedirectURIs, redirectURI)
	}
	if !uriOK {
		return "invalid_redirect_uri", "redirect_uri mismatch"
	}
	return "", ""
}

func buildRedirectTarget(redirectURI, code, state, issuer string) (string, error) {
	target, err := url.Parse(redirectURI)
	if err != nil {
		return "", err
	}
	tq := target.Query()
	tq.Set("code", code)
	if state != "" {
		tq.Set("state", state)
	}
	tq.Set("iss", issuer)
	target.RawQuery = tq.Encode()
	return target.String(), nil
}

func extractClientCreds(r *http.Request, form url.Values) (string, string) {
	clientID := form.Get("client_id")
	secret := form.Get("client_secret")
	if bid, bsec, ok := r.BasicAuth(); ok {
		if clientID == "" {
			clientID = bid
		}
		if secret == "" {
			secret = bsec
		}
	}
	return clientID, secret
}

func verifyPKCE(rec oauthCode, verifier string) bool {
	if rec.Challenge == "" {
		return true
	}
	expected := verifier
	if rec.Method != "plain" {
		sum := sha256.Sum256([]byte(verifier))
		expected = base64.RawURLEncoding.EncodeToString(sum[:])
	}
	return verifier != "" && SafeEqual(expected, rec.Challenge)
}

func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	host := u.Hostname()
	return u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1")
}

func SafeEqual(a, b string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failure: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
