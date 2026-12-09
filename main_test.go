package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"

func newTestConfig(t *testing.T) *config {
	t.Helper()
	for _, key := range []string{"RATE_LIMIT_PER_MINUTE", "TRUST_PROXY", "TRUST_CLOUDFLARE", "TINYLYTICS_SITE", "TINYLYTICS", "SITE_URL", "GEOIP_ENABLED"} {
		t.Setenv(key, "")
	}
	c, err := newConfig()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// get requests path from the public address 81.2.69.160
func get(h http.Handler, path, accept string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "81.2.69.160:5555"
	req.Header.Set("User-Agent", "test-agent")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func postLookup(h http.Handler, ips string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/lookup", strings.NewReader(url.Values{"ips": {ips}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.RemoteAddr = "81.2.69.160:5555"
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestContentNegotiation(t *testing.T) {
	c := newTestConfig(t)
	c.geo = newTestGeoDB(t)
	h := c.handler()

	t.Run("browser gets HTML", func(t *testing.T) {
		rec := get(h, "/", browserAccept)
		body := rec.Body.String()
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("content type %s", rec.Header().Get("Content-Type"))
		}
		for _, want := range []string{"<code>81.2.69.160</code>", "London", "United Kingdom (GB)", "AS20712, Andrews &amp; Arnold Ltd", "test-agent"} {
			if !strings.Contains(body, want) {
				t.Errorf("body is missing %q", want)
			}
		}
		if rec.Header().Get("Vary") != "Accept" {
			t.Error("missing Vary: Accept")
		}
	})

	for _, accept := range []string{"", "*/*"} {
		t.Run(fmt.Sprintf("curl with Accept %q gets the IP", accept), func(t *testing.T) {
			rec := get(h, "/", accept)
			if body := rec.Body.String(); body != "81.2.69.160\n" {
				t.Errorf("got %q", body)
			}
		})
	}

	t.Run("text/plain gets the details", func(t *testing.T) {
		body := get(h, "/", "text/plain").Body.String()
		for _, want := range []string{"IP: 81.2.69.160\n", "City: London\n", "ASN: AS20712\n"} {
			if !strings.Contains(body, want) {
				t.Errorf("body is missing %q:\n%s", want, body)
			}
		}
	})

	for _, tc := range []struct{ path, accept string }{{"/", "application/json"}, {"/json", ""}} {
		t.Run("JSON from "+tc.path, func(t *testing.T) {
			rec := get(h, tc.path, tc.accept)
			var info ipInfo
			if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
				t.Fatalf("%v: %s", err, rec.Body.String())
			}
			if info.IP != "81.2.69.160" || !info.Public || info.CountryCode != "GB" || info.ASN != 20712 {
				t.Errorf("got %+v", info)
			}
		})
	}
}

func TestPrivateVisitor(t *testing.T) {
	h := newTestConfig(t).handler()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.168.1.10:5555"
	req.Header.Set("Accept", "text/plain")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "IP: 192.168.1.10") || !strings.Contains(body, "Note: Private") || strings.Contains(body, "ASN") {
		t.Errorf("got %q", body)
	}
}

func TestNoGeoIP(t *testing.T) {
	// GeoIP off: no ASN line, no AS0
	body := get(newTestConfig(t).handler(), "/", "text/plain").Body.String()
	if body != "IP: 81.2.69.160\nUser-Agent: test-agent\n" {
		t.Errorf("got %q", body)
	}
}

func TestPicoBundled(t *testing.T) {
	h := newTestConfig(t).handler()

	for _, path := range []string{"/", "/lookup"} {
		rec := get(h, path, browserAccept)
		body := rec.Body.String()
		if !strings.Contains(body, `<link rel="stylesheet" href="/static/pico.min.css">`) {
			t.Errorf("%s: Pico CSS not linked", path)
		}
		if strings.Contains(body, "simplecss") || strings.Contains(body, "cdn.") {
			t.Errorf("%s: page still uses a CDN", path)
		}
		if !strings.Contains(body, `href="https://suspiciousbytes.com"`) {
			t.Errorf("%s: suspiciousbytes.com footer link missing", path)
		}
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.HasPrefix(csp, "default-src 'self';") || strings.Contains(csp, "style-src") {
			t.Errorf("%s: unexpected CSP %s", path, csp)
		}
	}

	rec := get(h, "/static/pico.min.css", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Pico CSS") {
		t.Errorf("bundled Pico CSS not served: %d", rec.Code)
	}
	if rec := get(h, "/static/", ""); rec.Code != http.StatusNotFound {
		t.Errorf("directory listing: got %d", rec.Code)
	}
}

func TestSiteSettings(t *testing.T) {
	c := newTestConfig(t)
	body := get(c.handler(), "/", browserAccept).Body.String()
	if strings.Contains(body, `rel="canonical"`) || strings.Contains(body, "tinylytics") {
		t.Error("canonical link or tinylytics shown while not configured")
	}
	if !strings.Contains(body, "curl http://example.com/json") {
		t.Error("examples should fall back to the request host")
	}

	t.Setenv("SITE_URL", "https://ip.suspiciousbytes.com/")
	t.Setenv("TINYLYTICS", "old_id") // the old name still works
	c, err := newConfig()
	if err != nil {
		t.Fatal(err)
	}
	rec := get(c.handler(), "/", browserAccept)
	body = rec.Body.String()
	for _, want := range []string{
		`<link rel="canonical" href="https://ip.suspiciousbytes.com/">`,
		"curl https://ip.suspiciousbytes.com/json",
		`<script defer src="https://tinylytics.app/js/script.js" data-site="old_id"></script>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body is missing %q", want)
		}
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self' https://tinylytics.app") {
		t.Error("CSP doesn't allow tinylytics")
	}

	t.Setenv("TINYLYTICS_SITE", `x" onload="alert(1)`)
	if _, err := newConfig(); err == nil {
		t.Error("invalid tinylytics ID accepted")
	}
}

func TestLookup(t *testing.T) {
	c := newTestConfig(t)
	c.geo = newTestGeoDB(t)
	h := c.handler()

	rec := postLookup(h, "81.2.69.160, nonsense\n10.0.0.1;9.9.9.9", nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	for _, want := range []string{"London", "AS20712", "not a valid IP address", "private or reserved address", "no data for this address"} {
		if !strings.Contains(body, want) {
			t.Errorf("body is missing %q", want)
		}
	}

	many := strings.Repeat("1.128.0.1 ", maxLookupIPs+5)
	body = postLookup(h, many, nil).Body.String()
	if !strings.Contains(body, fmt.Sprintf("Only the first %d of %d", maxLookupIPs, maxLookupIPs+5)) {
		t.Error("missing warning about the limit")
	}
	if n := strings.Count(body, "AS1221"); n != maxLookupIPs {
		t.Errorf("looked up %d addresses, want %d", n, maxLookupIPs)
	}

	if rec := postLookup(h, strings.Repeat("a", 70<<10), nil); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("large body: got %d", rec.Code)
	}

	rec = postLookup(h, "1.1.1.1", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") })
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site post: got %d", rec.Code)
	}
}

func TestLookupWithoutGeoIP(t *testing.T) {
	h := newTestConfig(t).handler()
	body := postLookup(h, "81.2.69.160", nil).Body.String()
	if !strings.Contains(body, "GeoIP lookups are turned off") || !strings.Contains(body, "location lookups are turned off") {
		t.Error("missing turned off message")
	}
}

func TestLookupRateLimit(t *testing.T) {
	c := newTestConfig(t)
	c.limiter = newRateLimiter(1.0/60, 2)
	h := c.handler()
	for i, want := range []int{200, 200, 429} {
		if rec := postLookup(h, "1.1.1.1", nil); rec.Code != want {
			t.Errorf("request %d: got %d, want %d", i+1, rec.Code, want)
		}
	}
}

func TestHealth(t *testing.T) {
	h := newTestConfig(t).handler()
	for _, path := range []string{"/healthz", "/health"} {
		if rec := get(h, path, ""); rec.Code != http.StatusOK {
			t.Errorf("%s: got %d", path, rec.Code)
		}
	}
}

func TestHealthGeoIPStatus(t *testing.T) {
	tests := []struct {
		name string
		geo  *geoDB
		want []string
	}{
		{"disabled", nil, []string{"ok\n", "geoip: disabled"}},
		{"nothing loaded yet", &geoDB{dir: t.TempDir()}, []string{"GeoLite2-City: not loaded", "GeoLite2-ASN: not loaded"}},
		{"loaded", newTestGeoDB(t), []string{"GeoLite2-City: loaded, built ", "GeoLite2-ASN: loaded, built "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestConfig(t)
			c.geo = tt.geo
			rec := get(c.handler(), "/healthz", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("got status %d, want 200 even without GeoIP data", rec.Code)
			}
			for _, want := range tt.want {
				if !strings.Contains(rec.Body.String(), want) {
					t.Errorf("body %q does not contain %q", rec.Body.String(), want)
				}
			}
		})
	}
}

func TestGeoStatusOutdated(t *testing.T) {
	g := newTestGeoDB(t)
	if s := g.status(time.Now()); strings.Contains(s, "outdated") {
		t.Errorf("fresh database reported as outdated: %q", s)
	}
	if s := g.status(time.Now().Add(30 * 24 * time.Hour)); !strings.Contains(s, "outdated") {
		t.Errorf("old database not reported as outdated: %q", s)
	}
}

func TestClientIP(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.5:4321"
	req.Header.Add("X-Forwarded-For", "6.6.6.6, 203.0.113.7")
	req.Header.Set("X-Real-IP", "7.7.7.7")
	req.Header.Set("CF-Connecting-IP", "8.8.8.8")

	tests := []struct {
		name string
		c    config
		want string
	}{
		{"no trust: headers ignored", config{}, "10.0.0.5"},
		{"proxy: last XFF entry", config{TrustProxy: true}, "203.0.113.7"},
		{"cloudflare", config{TrustCloudflare: true}, "8.8.8.8"},
	}
	for _, tt := range tests {
		if got := tt.c.clientIP(req).String(); got != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, got, tt.want)
		}
	}

	req.Header.Del("X-Forwarded-For")
	if got := (&config{TrustProxy: true}).clientIP(req).String(); got != "7.7.7.7" {
		t.Errorf("X-Real-IP fallback: got %s", got)
	}

	req.Header.Set("X-Forwarded-For", "not-an-ip")
	req.Header.Del("X-Real-IP")
	if got := (&config{TrustProxy: true}).clientIP(req).String(); got != "10.0.0.5" {
		t.Errorf("invalid header: got %s", got)
	}
}

func TestIsPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8":            true,
		"2606:4700::1111":    true,
		"::ffff:8.8.8.8":     true,
		"10.0.0.1":           false,
		"192.168.1.1":        false,
		"127.0.0.1":          false,
		"169.254.1.1":        false,
		"100.64.0.1":         false,
		"0.0.0.0":            false,
		"224.0.0.1":          false,
		"192.0.2.1":          false,
		"203.0.113.9":        false,
		"240.0.0.1":          false,
		"::1":                false,
		"fd00::1":            false,
		"fe80::1":            false,
		"2001:db8::1":        false,
		"::ffff:192.168.0.1": false,
		"ff02::1":            false,
	} {
		if got := isPublic(netip.MustParseAddr(addr)); got != want {
			t.Errorf("isPublic(%s) = %v, want %v", addr, got, want)
		}
	}
}
