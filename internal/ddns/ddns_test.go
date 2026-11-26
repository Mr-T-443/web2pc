package ddns

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"web2pc/internal/config"
)

func TestBuildDDNSRequestProviders(t *testing.T) {
	req, err := BuildDDNSRequest(context.Background(), config.DDNSConfig{
		Provider: "dynu", Hostname: "pbt-gameserver.freeddns.org", Username: "u", Password: "p",
	}, "1.2.3.4", "2001:db8::1")
	if err != nil {
		t.Fatalf("dynu build error: %v", err)
	}
	if !strings.Contains(req.URL.String(), "api.dynu.com/nic/update") || !strings.Contains(req.URL.String(), "myipv6=2001%3Adb8%3A%3A1") {
		t.Fatalf("unexpected dynu URL: %s", req.URL.String())
	}

	req2, err := BuildDDNSRequest(context.Background(), config.DDNSConfig{
		Provider: "custom", Hostname: "h.example.com", CustomURL: "https://ddns.example/up?h={{host}}&4={{ipv4}}",
	}, "5.6.7.8", "")
	if err != nil || !strings.Contains(req2.URL.String(), "5.6.7.8") {
		t.Fatalf("unexpected custom URL: %v %v", req2, err)
	}
}

func TestCheckDNSLocalhost(t *testing.T) {
	st, ips := CheckDNS(context.Background(), "localhost", "127.0.0.1", "::1")
	if st != "synced" || len(ips) == 0 {
		t.Fatalf("expected localhost DNS synced, got status=%s ips=%v", st, ips)
	}
}

func TestRateLimiterAllowsNormalTraffic(t *testing.T) {
	h := withRateLimit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.RemoteAddr = "203.0.113.10:12345"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}
