package server

import (
	"bufio"
	"embed"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ayush6624/sandbox/internal/registry"
)

//go:embed landing/index.html landing/landing.js landing/favicon.svg landing/og-image.png
var landingFS embed.FS

const landingCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// isPublicRoute lists every route reachable without credentials. Everything
// here is either static or deliberately coarse (aggregate latency, a
// rate-limited signup form).
func isPublicRoute(r *http.Request) bool {
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch r.URL.Path {
	case "/", "/assets/landing.js", "/favicon.svg", "/og-image.png", "/public/stats", "/dashboard", "/dashboard/app.js":
		return get
	case "/waitlist":
		return r.Method == http.MethodPost
	}
	return false
}

func (s *Server) handleLanding(w http.ResponseWriter, r *http.Request) {
	serveEmbedded(w, landingFS, "landing/index.html", "text/html; charset=utf-8", landingCSP)
}

// handleFavicon serves the logo mark; it is also the wordmark image in the
// landing page and dashboard headers.
func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	serveLandingImage(w, "landing/favicon.svg", "image/svg+xml")
}

// handleOGImage serves the social preview card. It is rendered from
// landing/og-card.html, so the benchmark figures in it are static.
func (s *Server) handleOGImage(w http.ResponseWriter, r *http.Request) {
	serveLandingImage(w, "landing/og-image.png", "image/png")
}

func serveLandingImage(w http.ResponseWriter, name, contentType string) {
	b, err := landingFS.ReadFile(name)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(b)
}

func (s *Server) handleLandingJS(w http.ResponseWriter, r *http.Request) {
	serveEmbedded(w, landingFS, "landing/landing.js", "text/javascript; charset=utf-8", landingCSP)
}

// publicStats is what the landing page's benchmark cards show. Latencies are
// server-side durations of recent successful metered API calls on this host.
type publicStats struct {
	Create      registry.ActionLatency `json:"create"`
	Fork        registry.ActionLatency `json:"fork"`
	Running     int                    `json:"running"`
	KVM         bool                   `json:"kvm"`
	KVMShare    int                    `json:"kvm_isolated_pct"`
	Isolation   string                 `json:"isolation"`
	CPU         string                 `json:"cpu,omitempty"`
	GeneratedAt time.Time              `json:"generated_at"`
}

type statsCache struct {
	mu   sync.Mutex
	at   time.Time
	body []byte
}

const statsWindow = 100

func (s *Server) handlePublicStats(w http.ResponseWriter, r *http.Request) {
	c := &s.publicStats
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.body == nil || time.Since(c.at) > 10*time.Second {
		st, err := s.computePublicStats(r)
		if err != nil {
			httpError(w, http.StatusInternalServerError, errors.New("stats unavailable"))
			return
		}
		c.body, _ = json.Marshal(st)
		c.at = time.Now()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=10")
	_, _ = w.Write(c.body)
}

func (s *Server) computePublicStats(r *http.Request) (publicStats, error) {
	ctx := r.Context()
	st := publicStats{GeneratedAt: time.Now().UTC(), Isolation: "direct", CPU: cpuModel()}
	if s.cfg.VMTemplate.Jailer != nil {
		st.Isolation = "jailer"
	}
	var err error
	if st.Create, err = s.reg.RecentActionLatency(ctx, registry.UsageCreate, statsWindow); err != nil {
		return st, err
	}
	if st.Fork, err = s.reg.RecentActionLatency(ctx, registry.UsageFork, statsWindow); err != nil {
		return st, err
	}
	sbs, err := s.reg.List(ctx)
	if err != nil {
		return st, err
	}
	for _, sb := range sbs {
		if sb.Status == registry.StatusRunning {
			st.Running++
		}
	}
	// Every sandbox is a Firecracker guest, and Firecracker runs only on KVM:
	// with /dev/kvm present there is no non-hardware-isolated execution path.
	if fi, err := os.Stat("/dev/kvm"); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		st.KVM, st.KVMShare = true, 100
	}
	return st, nil
}

var (
	cpuOnce  sync.Once
	cpuLabel string
)

func cpuModel() string {
	cpuOnce.Do(func() {
		f, err := os.Open("/proc/cpuinfo")
		if err != nil {
			return
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if k, v, ok := strings.Cut(sc.Text(), ":"); ok && strings.TrimSpace(k) == "model name" {
				cpuLabel = strings.Join(strings.Fields(v), " ")
				return
			}
		}
	})
	return cpuLabel
}

type waitlistRequest struct {
	Email string `json:"email"`
	Plan  string `json:"plan,omitempty"`
}

// waitlistPlans are the pricing-card CTAs the landing form can carry.
var waitlistPlans = map[string]bool{"developer": true, "pro": true, "enterprise": true}

func (s *Server) handleWaitlist(w http.ResponseWriter, r *http.Request) {
	if !s.waitlistLimiter.allow(clientIP(r), time.Now()) {
		w.Header().Set("Retry-After", "600")
		httpError(w, http.StatusTooManyRequests, errors.New("too many requests, try again later"))
		return
	}
	var body waitlistRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&body); err != nil {
		httpError(w, http.StatusBadRequest, errors.New("expected JSON body {\"email\": ...}"))
		return
	}
	email := strings.TrimSpace(body.Email)
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || len(email) > 254 || !strings.Contains(email[strings.LastIndexByte(email, '@'):], ".") {
		httpError(w, http.StatusBadRequest, errors.New("enter a valid email address"))
		return
	}
	plan := body.Plan
	if plan == "" {
		plan = "developer"
	}
	if !waitlistPlans[plan] {
		httpError(w, http.StatusBadRequest, errors.New("unknown plan"))
		return
	}
	switch err := s.reg.AddWaitlist(r.Context(), email, "landing:"+plan); {
	case errors.Is(err, registry.ErrWaitlistFull):
		httpError(w, http.StatusServiceUnavailable, errors.New("the beta waitlist is closed"))
		return
	case err != nil:
		httpError(w, http.StatusInternalServerError, errors.New("could not save your request"))
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "ok"})
}

func (s *Server) handleAdminWaitlist(w http.ResponseWriter, r *http.Request) {
	entries, err := s.reg.ListWaitlist(r.Context())
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

// clientIP is the address the request came from. Behind a local reverse
// proxy (the only way the TCP listener is exposed), that is the last hop the
// proxy appended to X-Forwarded-For; earlier entries are client-supplied.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(last) != nil {
				return last
			}
		}
	}
	return host
}

// Signups allowed per client IP per window.
const (
	waitlistLimit  = 5
	waitlistWindow = 10 * time.Minute
)

// rateLimiter is a fixed-window per-key counter for the public signup form;
// the zero value applies the waitlist limits.
type rateLimiter struct {
	mu   sync.Mutex
	hits map[string]*rateWindow
}

type rateWindow struct {
	start time.Time
	n     int
}

func (l *rateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[string]*rateWindow{}
	}
	if len(l.hits) > 10_000 {
		for k, v := range l.hits {
			if now.Sub(v.start) > waitlistWindow {
				delete(l.hits, k)
			}
		}
	}
	h := l.hits[key]
	if h == nil || now.Sub(h.start) > waitlistWindow {
		l.hits[key] = &rateWindow{start: now, n: 1}
		return true
	}
	if h.n >= waitlistLimit {
		return false
	}
	h.n++
	return true
}
