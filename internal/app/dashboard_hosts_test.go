package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"paperless/internal/config"
)

func testHostPolicy(service config.Service) *hostPolicy {
	policy := newHostPolicy(service)
	policy.systemName = func() string { return "Mac-Studio.fritz.box" }
	policy.bonjourName = func() string { return "Office-Mac" }
	return policy
}

func TestHostPolicy(t *testing.T) {
	always := []string{
		"localhost", "localhost:8844", "LOCALHOST.:8844", "127.0.0.1:8844", "[::1]:8844", "[::1]",
		"192.168.1.20:8844", "[fd00::1]:8844", "office-mac.local:8844", "Office-Mac.local.",
	}
	never := []string{
		"", ":8844", "attacker.example:8080", "attacker.example", "localhost.attacker.example", "127.0.0.1.attacker.example",
		"other.local:8844", "office-mac.local.attacker.example", "office-mac.attacker.example", "attacker.example:bad:port",
	}
	for _, test := range []struct {
		name           string
		service        config.Service
		allowed, other []string
	}{
		{"loopback", config.Service{Host: "127.0.0.1"}, nil,
			// A network can choose these names, and nothing on it can reach a loopback bind.
			[]string{"mac-studio.fritz.box:8844", "mac-studio:8844", "office-mac:8844"}},
		{"localhost bind", config.Service{Host: "localhost"}, nil, []string{"mac-studio.fritz.box"}},
		{"IPv6 loopback", config.Service{Host: "::1"}, nil, []string{"mac-studio.fritz.box"}},
		{"all interfaces", config.Service{Host: "0.0.0.0"},
			[]string{"mac-studio.fritz.box:8844", "mac-studio:8844", "mac-studio.local", "office-mac:8844"}, []string{"other.fritz.box"}},
		{"configured hostname", config.Service{Host: "Archive.lan"}, []string{"archive.lan:8844"}, []string{"archive"}},
		{"proxy names", config.Service{Host: "127.0.0.1", AllowedHosts: []string{" Paperless.example.com ", "docs.example.com:443"}},
			[]string{"paperless.example.com", "docs.example.com:8443"}, []string{"example.com", "sub.paperless.example.com"}},
		{"invalid entries", config.Service{Host: "127.0.0.1", AllowedHosts: []string{"*", "", "https://site.example/", "*.example.com"}},
			nil, []string{"*", "site.example", "a.example.com"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			policy := testHostPolicy(test.service)
			for _, host := range append(test.allowed, always...) {
				if !policy.allows(host) {
					t.Errorf("rejected %q", host)
				}
			}
			for _, host := range append(test.other, never...) {
				if policy.allows(host) {
					t.Errorf("allowed %q", host)
				}
			}
		})
	}
}

func TestHostPolicySkipsLookupForUnrelatedNames(t *testing.T) {
	policy := testHostPolicy(config.Service{Host: "0.0.0.0"})
	policy.bonjourName = func() string { t.Fatal("looked up the Bonjour name"); return "" }
	policy.allows("attacker.example")
}

func TestCachedNameRefreshesAndSurvivesFailedLookups(t *testing.T) {
	calls := 0
	lookup := func() (string, error) {
		calls++
		if calls == 2 {
			return "", errors.New("timed out")
		}
		return "office-mac", nil
	}
	cached := cacheName(time.Hour, lookup)
	if cached() != "office-mac" || cached() != "office-mac" || calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
	calls = 0
	expired := cacheName(0, lookup)
	if expired() != "office-mac" || expired() != "office-mac" || calls != 2 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestDashboardRejectsReboundHostOnEveryRoute(t *testing.T) {
	// No processor state: rejected requests must never reach a handler.
	handler := (&Processor{cfg: config.Config{Service: config.Service{Host: "127.0.0.1"}}}).handler()
	for _, route := range []string{
		"GET /", "GET /favicon.ico", "GET /api/dashboard", "GET /api/dashboard/events", "GET /api/jobs", "GET /api/unknown",
		"GET /api/jobs/12345678/selected.pdf", "GET /api/uploads/12345678/events",
		"GET /files/12345678/raw", "GET /files/12345678/pages/1/cleaned",
		"POST /api/jobs/12345678/approve", "POST /api/jobs/12345678/reject", "POST /api/uploads",
		"POST /api/internal/dashboard/notify",
	} {
		method, path, _ := strings.Cut(route, " ")
		request := httptest.NewRequest(method, "http://attacker.example:8080"+path, strings.NewReader(`{}`))
		request.Header.Set("Origin", "http://attacker.example:8080")
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set("X-Forwarded-Host", "localhost")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "allowed_hosts") {
			t.Errorf("%s: %d %s", route, response.Code, response.Body.String())
		}
	}
}

func TestDashboardRelayPassesHostCheck(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "0.0.0.0", "::", "::1", "localhost", "archive.lan", "192.168.1.20"} {
		cfg := testServerConfig(t.TempDir())
		cfg.Service.Host = host
		p := &Processor{cfg: cfg}
		stop, err := p.startDashboardRelay(cfg.DashboardURL())
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, cfg.DashboardURL()+"/api/internal/dashboard/notify", nil)
		request.Header.Set("Authorization", "Bearer "+p.dashboardRelayToken)
		response := httptest.NewRecorder()
		p.handler().ServeHTTP(response, request)
		stop()
		if response.Code != http.StatusNoContent {
			t.Errorf("%s: %d %s", host, response.Code, response.Body.String())
		}
	}
}
