package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"paperless/internal/config"
)

// hostPolicy decides which Host headers the dashboard answers. Without it, a
// website could point its own domain at this server (DNS rebinding) and be
// treated as same-origin by the browser. IP literals are safe because they
// involve no DNS lookup an attacker could change.
type hostPolicy struct {
	allowed map[string]bool
	// networkBind is true when other machines can connect directly. Only then is
	// the system hostname trusted: macOS may take it from DHCP or reverse DNS, so
	// for a loopback bind an untrusted network could otherwise choose it.
	networkBind bool
	systemName  func() string
	bonjourName func() string
}

func newHostPolicy(service config.Service) *hostPolicy {
	policy := &hostPolicy{
		allowed:     map[string]bool{"localhost": true},
		networkBind: !isLoopbackBind(service.Host),
		systemName:  systemHostname,
		bonjourName: cachedBonjourName,
	}
	if host := hostWithoutPort(service.Host); host != "" {
		policy.allowed[host] = true
	}
	for _, entry := range service.AllowedHosts {
		host := hostWithoutPort(strings.TrimSpace(entry))
		if !isHostname(host) {
			slog.Warn("ignoring invalid service.allowed_hosts entry; use a plain hostname such as paperless.example.com", "entry", entry)
			continue
		}
		policy.allowed[host] = true
	}
	return policy
}

func (p *hostPolicy) allows(hostHeader string) bool {
	host := hostWithoutPort(hostHeader)
	if host == "" {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil || p.allowed[host] {
		return true
	}
	if p.networkBind {
		if name := hostWithoutPort(p.systemName()); name != "" {
			short, _, _ := strings.Cut(name, ".")
			if host == name || host == short || host == short+".local" {
				return true
			}
		}
	}
	// Only these forms can match, so other unknown hosts never start a lookup.
	isLocal := strings.HasSuffix(host, ".local")
	if !isLocal && (!p.networkBind || strings.Contains(host, ".")) {
		return false
	}
	name := hostWithoutPort(p.bonjourName())
	return name != "" && (host == name+".local" || (p.networkBind && host == name))
}

func (p *hostPolicy) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p.allows(r.Host) {
			next.ServeHTTP(w, r)
			return
		}
		writeAPIError(w, fmt.Errorf("host %q is not allowed; if you use this address for Paperless, add its hostname to allowed_hosts under [service] in config.toml and restart Paperless", r.Host), http.StatusForbidden)
	})
}

// hostWithoutPort normalizes a Host header or configured host for comparison.
func hostWithoutPort(value string) string {
	host, _, err := net.SplitHostPort(value)
	if err != nil {
		host = value
		if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
		}
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

func isHostname(host string) bool {
	if host == "" {
		return false
	}
	for _, char := range host {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' && char != '.' && char != '_' {
			return false
		}
	}
	return true
}

func isLoopbackBind(host string) bool {
	host = hostWithoutPort(host)
	if host == "localhost" {
		return true
	}
	address, err := netip.ParseAddr(host)
	return err == nil && address.IsLoopback()
}

func systemHostname() string {
	name, _ := os.Hostname()
	return name
}

// cachedBonjourName returns the user's Local Hostname from Sharing settings. It
// is looked up again periodically because macOS renames it on conflicts.
var cachedBonjourName = cacheName(time.Minute, func() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--get", "LocalHostName").Output()
	return strings.TrimSpace(string(output)), err
})

func cacheName(ttl time.Duration, lookup func() (string, error)) func() string {
	var mu sync.Mutex
	var name string
	var checked time.Time
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		if checked.IsZero() || time.Since(checked) >= ttl {
			if found, err := lookup(); err == nil {
				name = found
			}
			checked = time.Now()
		}
		return name
	}
}
