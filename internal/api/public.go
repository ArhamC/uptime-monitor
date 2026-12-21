package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ArhamC/uptime-monitor/internal/store"
)

// Checker runs one check right away. *monitor.Checker satisfies it.
type Checker interface {
	Check(ctx context.Context, siteID int64, url string) store.Check
}

// listPublicSites returns the homepage's status board. No login needed.
// ?q= filters by name or URL, case-insensitively.
func (s *Server) listPublicSites(w http.ResponseWriter, r *http.Request) {
	sites, err := s.store.ListPublicSites(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	out := make([]SiteStatus, 0, len(sites))
	for _, site := range sites {
		if q != "" && !strings.Contains(strings.ToLower(site.Name+" "+site.URL), q) {
			continue
		}
		st, err := s.status(r, site)
		if err != nil {
			s.serverError(w, err)
			return
		}
		out = append(out, st)
	}
	writeJSON(w, http.StatusOK, out)
}

type checkRequest struct {
	URL string `json:"url"`
}

// CheckResult is the answer to "is this site up right now?".
type CheckResult struct {
	URL        string    `json:"url"`
	Up         bool      `json:"up"`
	StatusCode int       `json:"status_code"`
	ResponseMS int64     `json:"response_ms"`
	Error      string    `json:"error,omitempty"`
	CheckedAt  time.Time `json:"checked_at"`
}

// checkNow checks any URL once, without saving anything. No login needed,
// but it is rate limited because it makes the server send a request.
func (s *Server) checkNow(w http.ResponseWriter, r *http.Request) {
	var req checkRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	target, ok := normalizeURL(req.URL)
	if !ok {
		writeError(w, http.StatusBadRequest, "enter a website address, like example.com")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	c := s.checker.Check(ctx, 0, target)
	writeJSON(w, http.StatusOK, CheckResult{
		URL:        target,
		Up:         c.Up,
		StatusCode: c.StatusCode,
		ResponseMS: c.ResponseMS,
		Error:      c.Error,
		CheckedAt:  c.CheckedAt,
	})
}

// normalizeURL accepts "example.com" as well as full URLs, and returns an
// http(s) URL or false.
func normalizeURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return "", false
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	// A bare word like "hello" isn't a website.
	if !strings.Contains(u.Hostname(), ".") && u.Hostname() != "localhost" {
		return "", false
	}
	return u.String(), true
}
