package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"
)

// Templates and static files, including Pico CSS, are built into the binary
//
//go:embed html static
var files embed.FS

// maxLookupIPs is the most addresses the lookup page handles at once
const maxLookupIPs = 100

type config struct {
	SiteTitle string
	// SiteURL is the public address, like https://ip.suspiciousbytes.com,
	// used for the canonical link and the examples
	SiteURL string
	// TinylyticsSite is the tinylytics.app site ID. Empty turns analytics off.
	TinylyticsSite  string
	TrustProxy      bool
	TrustCloudflare bool
	// csp is the Content-Security-Policy, which allows tinylytics when it's on
	csp       string
	templates *template.Template
	limiter   *rateLimiter
	// geo is nil when GeoIP lookups are turned off
	geo *geoDB
}

// pageData holds everything the templates use
type pageData struct {
	PageTitle      string
	SiteURL        string
	TinylyticsSite string
	// BaseURL is used in the command line examples
	BaseURL string
	// Page is the current page, to highlight it in the menu
	Page         string
	GeoIPEnabled bool

	Info *ipInfo

	MaxIPs   int
	RawInput string
	Results  []lookupResult
	Error    string
	Warning  string
}

// ipInfo is what the home page shows about the visitor
type ipInfo struct {
	IP            string `json:"ip"`
	Public        bool   `json:"ip_public"`
	UserAgent     string `json:"user_agent"`
	City          string `json:"city,omitempty"`
	Country       string `json:"country,omitempty"`
	CountryCode   string `json:"country_code,omitempty"`
	Continent     string `json:"continent,omitempty"`
	ContinentCode string `json:"continent_code,omitempty"`
	ASN           uint   `json:"asn,omitempty"`
	Organization  string `json:"organization,omitempty"`
	Note          string `json:"note,omitempty"`
}

type lookupResult struct {
	IP string
	geoInfo
	Error string
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "check that the server on PORT is healthy and exit")
	flag.Parse()

	// Load .env file if it exists
	godotenv.Load()

	port := getEnv("PORT", "8080")

	// Used by the Docker HEALTHCHECK, as the image has no curl
	if *healthcheck {
		os.Exit(checkHealth(port))
	}

	if getEnv("LOG_LEVEL", "") == "debug" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}

	c, err := newConfig()
	if err != nil {
		slog.Error("loading config", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if c.geo != nil {
		creds, err := maxmindCredentials()
		if err != nil {
			slog.Error("GeoIP is enabled but MaxMind is not configured", "error", err)
			os.Exit(1)
		}
		interval, err := getEnvInt("GEOIP_REFRESH_INTERVAL_HOURS", 72)
		if err != nil {
			slog.Error("loading config", "error", err)
			os.Exit(1)
		}
		// Downloads run in the background, so the site is up right away.
		// Databases from an earlier run are used until then.
		go c.geo.keepUpdated(ctx, creds, time.Duration(max(1, interval))*time.Hour)
	}

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           c.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	go func() {
		slog.Info("starting server", "addr", srv.Addr, "geoip", c.geo != nil)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server stopped", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown", "error", err)
		os.Exit(1)
	}
	slog.Info("stopped")
}

// newConfig reads the settings from the environment
func newConfig() (*config, error) {
	perMinute, err := getEnvInt("RATE_LIMIT_PER_MINUTE", 10)
	if err != nil {
		return nil, err
	}
	burst, err := getEnvInt("RATE_LIMIT_BURST", 5)
	if err != nil {
		return nil, err
	}

	c := &config{
		SiteTitle:       getEnv("SITE_TITLE", "What is my IP?"),
		SiteURL:         strings.TrimRight(getEnv("SITE_URL", ""), "/"),
		TrustProxy:      getEnv("TRUST_PROXY", "false") == "true",
		TrustCloudflare: getEnv("TRUST_CLOUDFLARE", "false") == "true",
	}

	c.TinylyticsSite = strings.TrimSpace(getEnv("TINYLYTICS_SITE", ""))
	if old := strings.TrimSpace(getEnv("TINYLYTICS", "")); c.TinylyticsSite == "" && old != "" {
		slog.Warn("TINYLYTICS is renamed to TINYLYTICS_SITE, please update your settings")
		c.TinylyticsSite = old
	}
	if c.TinylyticsSite != "" && strings.Trim(c.TinylyticsSite, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
		return nil, errors.New("TINYLYTICS_SITE may only contain letters, digits, _ and -")
	}
	c.csp = contentSecurityPolicy(c.TinylyticsSite != "")

	if getEnv("GEOIP_ENABLED", "false") == "true" {
		c.geo = &geoDB{dir: getEnv("GEOIP_DIR", "geoip")}
	}
	if perMinute > 0 {
		c.limiter = newRateLimiter(float64(perMinute)/60, max(1, burst))
	}

	c.templates, err = template.ParseFS(files, "html/*.html")
	return c, err
}

// handler sets up the routes and middleware
func (c *config) handler() http.Handler {
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err) // the embedded directory always exists
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", c.home)
	mux.HandleFunc("GET /json", c.homeJSON)
	mux.HandleFunc("GET /lookup", c.lookupForm)
	mux.HandleFunc("POST /lookup", c.lookupPost)
	// health always answers 200 while the server runs. A missing GeoIP
	// database is reported in the body but isn't a failure: restarting the
	// container wouldn't fix it and would only use up MaxMind downloads.
	health := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		status := "geoip: disabled\n"
		if c.geo != nil {
			status = c.geo.status(time.Now())
		}
		fmt.Fprint(w, "ok\n"+status)
	}
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET /health", health) // older name, kept for existing monitors
	mux.Handle("GET /static/", http.StripPrefix("/static/", noDirListing(http.FileServerFS(static))))

	// Rejects cross-site form posts, based on the Sec-Fetch-Site and Origin
	// headers that browsers send
	csrf := http.NewCrossOriginProtection()

	return securityHeaders(c.csp, c.logRequests(csrf.Handler(mux)))
}

// visitorInfo collects what is known about the visitor's address
func (c *config) visitorInfo(r *http.Request) *ipInfo {
	addr := c.clientIP(r)
	info := &ipInfo{
		IP:        addr.String(),
		Public:    isPublic(addr),
		UserAgent: r.UserAgent(),
	}
	if !info.Public {
		info.Note = "Private or reserved IP address, so there is no location data"
		return info
	}
	if c.geo == nil {
		return info
	}
	geo, err := c.geo.lookup(addr)
	if err != nil {
		slog.Debug("geoip lookup", "error", err)
		return info
	}
	info.City, info.Country, info.CountryCode = geo.City, geo.Country, geo.CountryCode
	info.Continent, info.ContinentCode = geo.Continent, geo.ContinentCode
	info.ASN, info.Organization = geo.ASN, geo.Organization
	return info
}

// home answers in the format the client asks for. Browsers get the page,
// command line tools like curl get just the address.
func (c *config) home(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Vary", "Accept")
	info := c.visitorInfo(r)
	accept := r.Header.Get("Accept")

	switch {
	case strings.Contains(accept, "text/html"):
		c.render(w, r, http.StatusOK, "index", pageData{Page: "home", Info: info})
	case strings.Contains(accept, "application/json"):
		writeJSON(w, info)
	case strings.Contains(accept, "text/plain"):
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, plainText(info))
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, info.IP)
	}
}

func (c *config) homeJSON(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, c.visitorInfo(r))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

// plainText lists the known fields, one per line, leaving out unknown ones
func plainText(info *ipInfo) string {
	var b strings.Builder
	line := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&b, "%s: %s\n", name, value)
		}
	}
	line("IP", info.IP)
	line("User-Agent", info.UserAgent)
	line("Note", info.Note)
	line("City", info.City)
	line("Country", info.Country)
	line("Country Code", info.CountryCode)
	line("Continent", info.Continent)
	line("Continent Code", info.ContinentCode)
	if info.ASN != 0 {
		line("ASN", "AS"+strconv.FormatUint(uint64(info.ASN), 10))
	}
	line("Organization", info.Organization)
	return b.String()
}

func (c *config) lookupForm(w http.ResponseWriter, r *http.Request) {
	c.render(w, r, http.StatusOK, "lookup", pageData{Page: "lookup"})
}

func (c *config) lookupPost(w http.ResponseWriter, r *http.Request) {
	data := pageData{Page: "lookup"}

	// 100 addresses fit easily in a few KB
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			data.Error = "The request is too large."
			c.render(w, r, http.StatusRequestEntityTooLarge, "lookup", data)
			return
		}
		data.Error = "The form could not be read."
		c.render(w, r, http.StatusBadRequest, "lookup", data)
		return
	}
	data.RawInput = r.PostFormValue("ips")

	if c.limiter != nil && !c.limiter.allow(c.clientIP(r).String()) {
		w.Header().Set("Retry-After", "60")
		data.Error = "Too many lookups, please wait a minute and try again."
		c.render(w, r, http.StatusTooManyRequests, "lookup", data)
		return
	}

	fields := strings.FieldsFunc(data.RawInput, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	if len(fields) > maxLookupIPs {
		data.Warning = fmt.Sprintf("Only the first %d of %d addresses were looked up.", maxLookupIPs, len(fields))
		fields = fields[:maxLookupIPs]
	}

	for _, field := range fields {
		result := lookupResult{IP: field}
		addr, err := netip.ParseAddr(field)
		switch {
		case err != nil:
			result.Error = "not a valid IP address"
		case !isPublic(addr):
			result.Error = "private or reserved address"
		case c.geo == nil:
			result.Error = "GeoIP lookups are turned off"
		default:
			geo, err := c.geo.lookup(addr)
			if err != nil {
				result.Error = "no data for this address"
			} else {
				result.geoInfo = geo
			}
		}
		data.Results = append(data.Results, result)
	}
	if len(fields) == 0 {
		data.Error = "Enter at least one IP address."
	}
	c.render(w, r, http.StatusOK, "lookup", data)
}

// render fills in the fields every page needs and renders the template.
// It renders into a buffer first, so a template error never sends half a page.
func (c *config) render(w http.ResponseWriter, r *http.Request, status int, name string, data pageData) {
	data.PageTitle = c.SiteTitle
	data.SiteURL = c.SiteURL
	data.TinylyticsSite = c.TinylyticsSite
	data.GeoIPEnabled = c.geo != nil
	data.MaxIPs = maxLookupIPs
	data.BaseURL = c.SiteURL
	if data.BaseURL == "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		data.BaseURL = scheme + "://" + r.Host
	}

	var buf bytes.Buffer
	if err := c.templates.ExecuteTemplate(&buf, name, data); err != nil {
		slog.Error("rendering template", "template", name, "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

// contentSecurityPolicy only allows the site's own files, so Pico CSS has to
// be served by the app itself. When analytics is on, the tinylytics script
// and the requests it sends are allowed too.
func contentSecurityPolicy(tinylytics bool) string {
	script, connect, img := "'self'", "'self'", "'self' data:"
	if tinylytics {
		script += " https://tinylytics.app"
		connect += " https://tinylytics.app"
		img += " https://tinylytics.app"
	}
	return "default-src 'self'; script-src " + script + "; connect-src " + connect +
		"; img-src " + img + "; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
}

// securityHeaders adds the security headers to every response
func securityHeaders(csp string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		// Only sent over HTTPS, as reported by the proxy in X-Forwarded-Proto
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// statusRecorder remembers the status code so it can be logged
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the real ResponseWriter
func (s *statusRecorder) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

// logRequests logs every request with its status and duration
func (c *config) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if r.URL.Path == "/healthz" || r.URL.Path == "/health" {
			return
		}
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start),
			"remote", c.clientIP(r).String(),
		)
	})
}

// noDirListing returns 404 for directories instead of listing their files
func noDirListing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// checkHealth asks the running server for /healthz and returns the exit code
func checkHealth(port string) int {
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

// getEnv returns an environment variable, or fallback when it isn't set
func getEnv(key, fallback string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return fallback
}

func getEnvInt(key string, fallback int) (int, error) {
	value, exists := os.LookupEnv(key)
	if !exists || value == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, errors.New(key + " must be a number")
	}
	return n, nil
}
