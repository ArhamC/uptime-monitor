// Package api exposes the monitor over HTTP: a JSON REST API under /api and
// the dashboard's static files at /.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ArhamC/uptime-monitor/internal/store"
)

// Scheduler starts and stops monitoring. *monitor.Manager satisfies it.
type Scheduler interface {
	Start(site store.Site)
	Stop(siteID int64)
}

// Alerts sends test alerts. *alert.Dispatcher satisfies it.
type Alerts interface {
	SendTest(ctx context.Context, user store.User) error
	EmailEnabled() bool
}

// Deps are the parts of the app the API talks to.
type Deps struct {
	Store     *store.Store
	Scheduler Scheduler
	Alerts    Alerts
	Checker   Checker // for one-off checks from the homepage
	Logger    *slog.Logger
	Static    fs.FS // dashboard files; nil to serve only the API
}

// Options are server settings that come from configuration.
type Options struct {
	AllowSignup bool // let anyone create an account
	TrustProxy  bool // running behind a reverse proxy (e.g. Fly.io) that sets X-Forwarded-* headers
}

const (
	historyLength   = 30 // checks shown in each dashboard bar chart
	minInterval     = 10
	maxInterval     = 3600
	defaultInterval = 60
	maxSitesPerUser = 50
)

// Server holds the API's dependencies.
type Server struct {
	store     *store.Store
	scheduler Scheduler
	alerts    Alerts
	checker   Checker
	logger    *slog.Logger
	opts      Options
	limiter   *rateLimiter // login, sign-up, test alerts
	checks    *rateLimiter // one-off checks from the homepage
}

// New builds the HTTP handler for the whole app.
func New(d Deps, opts Options) http.Handler {
	s := &Server{
		store:     d.Store,
		scheduler: d.Scheduler,
		alerts:    d.Alerts,
		checker:   d.Checker,
		logger:    d.Logger,
		opts:      opts,
		limiter:   newRateLimiter(10, time.Minute),
		checks:    newRateLimiter(20, time.Minute),
	}
	static := d.Static

	// Go 1.22+ routing: method and path wildcards right in the pattern.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)

	// Public: no login needed.
	mux.HandleFunc("GET /api/public/sites", s.listPublicSites)
	mux.HandleFunc("POST /api/check", s.limitWith(s.checks, s.checkNow))

	mux.HandleFunc("POST /api/auth/register", s.limit(s.register))
	mux.HandleFunc("POST /api/auth/login", s.limit(s.login))
	mux.HandleFunc("POST /api/auth/logout", s.logout)
	mux.HandleFunc("GET /api/auth/me", s.requireUser(s.me))

	mux.HandleFunc("GET /api/sites", s.requireUser(s.listSites))
	mux.HandleFunc("POST /api/sites", s.requireUser(s.createSite))
	mux.HandleFunc("GET /api/sites/{id}", s.requireUser(s.getSite))
	mux.HandleFunc("DELETE /api/sites/{id}", s.requireUser(s.deleteSite))
	mux.HandleFunc("GET /api/sites/{id}/checks", s.requireUser(s.listChecks))

	mux.HandleFunc("GET /api/settings", s.requireUser(s.getSettings))
	mux.HandleFunc("PUT /api/settings", s.requireUser(s.putSettings))
	mux.HandleFunc("POST /api/settings/test", s.limit(s.requireUser(s.testAlert)))

	if static != nil {
		mux.Handle("GET /", http.FileServerFS(static))
	}
	return s.securityHeaders(s.logRequests(mux))
}

// SiteStatus is a site plus everything the dashboard needs to draw it.
type SiteStatus struct {
	store.Site
	Status    string        `json:"status"` // "up", "down" or "pending"
	LastCheck *store.Check  `json:"last_check"`
	Stats24h  store.Stats   `json:"stats_24h"`
	History   []store.Check `json:"history"` // oldest first
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) listSites(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())
	sites, err := s.store.ListSites(r.Context(), user.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := make([]SiteStatus, 0, len(sites))
	for _, site := range sites {
		st, err := s.status(r, site)
		if err != nil {
			s.serverError(w, err)
			return
		}
		out = append(out, st)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getSite(w http.ResponseWriter, r *http.Request) {
	site, ok := s.lookup(w, r)
	if !ok {
		return
	}
	st, err := s.status(r, site)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

type createRequest struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Interval int    `json:"interval_seconds"`
}

func (s *Server) createSite(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())
	var req createRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if msg := validate(&req); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	existing, err := s.store.ListSites(r.Context(), user.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if len(existing) >= maxSitesPerUser {
		writeError(w, http.StatusBadRequest, "you can monitor up to 50 sites")
		return
	}

	site, err := s.store.AddSite(r.Context(), user.ID, req.Name, req.URL, req.Interval)
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.scheduler.Start(site)
	w.Header().Set("Location", "/api/sites/"+strconv.FormatInt(site.ID, 10))
	writeJSON(w, http.StatusCreated, site)
}

func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request) {
	site, ok := s.lookup(w, r)
	if !ok {
		return
	}
	s.scheduler.Stop(site.ID)
	if err := s.store.DeleteSite(r.Context(), site.ID, site.UserID); err != nil {
		s.serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listChecks(w http.ResponseWriter, r *http.Request) {
	site, ok := s.lookup(w, r)
	if !ok {
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			writeError(w, http.StatusBadRequest, "limit must be a number from 1 to 1000")
			return
		}
		limit = n
	}
	checks, err := s.store.RecentChecks(r.Context(), site.ID, limit)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, checks)
}

// ---------- helpers ----------

// validate checks and normalises a create request, returning an error message.
func validate(req *createRequest) string {
	req.Name = strings.TrimSpace(req.Name)
	req.URL = strings.TrimSpace(req.URL)
	if req.Name == "" || len(req.Name) > 100 {
		return "name is required (max 100 characters)"
	}
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "url must be a full http:// or https:// address"
	}
	if req.Interval == 0 {
		req.Interval = defaultInterval
	}
	if req.Interval < minInterval || req.Interval > maxInterval {
		return "interval_seconds must be between 10 and 3600"
	}
	return ""
}

// lookup reads {id} from the path and loads that site if it belongs to the
// logged-in user, writing an error response itself when that fails.
func (s *Server) lookup(w http.ResponseWriter, r *http.Request) (store.Site, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "site id must be a number")
		return store.Site{}, false
	}
	site, err := s.store.GetSite(r.Context(), id, currentUser(r.Context()).ID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "site not found")
		return store.Site{}, false
	}
	if err != nil {
		s.serverError(w, err)
		return store.Site{}, false
	}
	return site, true
}

func (s *Server) status(r *http.Request, site store.Site) (SiteStatus, error) {
	ctx := r.Context()
	recent, err := s.store.RecentChecks(ctx, site.ID, historyLength)
	if err != nil {
		return SiteStatus{}, err
	}
	stats, err := s.store.StatsSince(ctx, site.ID, time.Now().Add(-24*time.Hour))
	if err != nil {
		return SiteStatus{}, err
	}

	st := SiteStatus{Site: site, Status: "pending", Stats24h: stats}
	if len(recent) > 0 {
		last := recent[0]
		st.LastCheck = &last
		st.Status = "down"
		if last.Up {
			st.Status = "up"
		}
	}
	// RecentChecks is newest-first; charts read left to right, oldest first.
	for i := len(recent) - 1; i >= 0; i-- {
		st.History = append(st.History, recent[i])
	}
	if st.History == nil {
		st.History = []store.Check{}
	}
	return st, nil
}

// decodeJSON reads a small JSON body into v, writing a 400 on failure.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func (s *Server) serverError(w http.ResponseWriter, err error) {
	s.logger.Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// statusRecorder remembers the status code so it can be logged.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// logRequests is middleware: it wraps every handler to log method, path,
// status and duration.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		// The dashboard polls GET /api/sites every few seconds, so only log
		// changes and failures to keep the output readable. 401s are normal
		// before logging in.
		if strings.HasPrefix(r.URL.Path, "/api/") &&
			(r.Method != http.MethodGet || (rec.status >= 400 && rec.status != http.StatusUnauthorized)) {
			s.logger.Info("request", "method", r.Method, "path", r.URL.Path,
				"status", rec.status, "duration", time.Since(start).Round(time.Microsecond))
		}
	})
}

// securityHeaders adds browser hardening headers to every response.
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}
