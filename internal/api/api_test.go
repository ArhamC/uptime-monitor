package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ArhamC/uptime-monitor/internal/store"
)

// fakeScheduler records which sites were started and stopped instead of
// making real HTTP requests.
type fakeScheduler struct {
	mu      sync.Mutex
	started []int64
	stopped []int64
}

func (f *fakeScheduler) Start(s store.Site) {
	f.mu.Lock()
	f.started = append(f.started, s.ID)
	f.mu.Unlock()
}
func (f *fakeScheduler) Stop(id int64) { f.mu.Lock(); f.stopped = append(f.stopped, id); f.mu.Unlock() }

func setup(t *testing.T) (http.Handler, *store.Store, *fakeScheduler) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sched := &fakeScheduler{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(st, sched, logger, nil), st, sched
}

func do(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(method, path, r)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCreateAndListSites(t *testing.T) {
	h, _, sched := setup(t)

	rec := do(t, h, "POST", "/api/sites", `{"name":"Example","url":"https://example.com","interval_seconds":30}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: status %d, body %s", rec.Code, rec.Body)
	}
	var created store.Site
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.ID == 0 || created.Interval != 30 {
		t.Errorf("created = %+v", created)
	}
	if len(sched.started) != 1 || sched.started[0] != created.ID {
		t.Errorf("creating a site should start monitoring it, started = %v", sched.started)
	}

	rec = do(t, h, "GET", "/api/sites", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status %d", rec.Code)
	}
	var sites []SiteStatus
	if err := json.NewDecoder(rec.Body).Decode(&sites); err != nil {
		t.Fatal(err)
	}
	if len(sites) != 1 || sites[0].Status != "pending" || sites[0].Name != "Example" {
		t.Errorf("list = %+v", sites)
	}
}

func TestCreateDefaultsInterval(t *testing.T) {
	h, _, _ := setup(t)
	rec := do(t, h, "POST", "/api/sites", `{"name":"Example","url":"https://example.com"}`)
	var created store.Site
	_ = json.NewDecoder(rec.Body).Decode(&created)
	if created.Interval != defaultInterval {
		t.Errorf("interval = %d, want default %d", created.Interval, defaultInterval)
	}
}

func TestCreateValidation(t *testing.T) {
	h, _, _ := setup(t)
	cases := map[string]string{
		"bad json":         `{"name":`,
		"missing name":     `{"url":"https://example.com"}`,
		"not a url":        `{"name":"x","url":"example"}`,
		"wrong scheme":     `{"name":"x","url":"ftp://example.com"}`,
		"interval too low": `{"name":"x","url":"https://example.com","interval_seconds":1}`,
		"unknown field":    `{"name":"x","url":"https://example.com","color":"red"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := do(t, h, "POST", "/api/sites", body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status %d, want 400 (body %s)", rec.Code, rec.Body)
			}
		})
	}
}

func TestSiteStatusFromChecks(t *testing.T) {
	h, st, _ := setup(t)
	ctx := context.Background()
	site, _ := st.AddSite(ctx, "Example", "https://example.com", 60)
	now := time.Now()
	_ = st.AddCheck(ctx, store.Check{SiteID: site.ID, CheckedAt: now.Add(-2 * time.Minute), Up: true, StatusCode: 200, ResponseMS: 120})
	_ = st.AddCheck(ctx, store.Check{SiteID: site.ID, CheckedAt: now.Add(-time.Minute), Up: false, StatusCode: 503, Error: "503 Service Unavailable"})

	rec := do(t, h, "GET", "/api/sites/"+strconv.FormatInt(site.ID, 10), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var got SiteStatus
	_ = json.NewDecoder(rec.Body).Decode(&got)
	if got.Status != "down" {
		t.Errorf("status = %q, want down (latest check failed)", got.Status)
	}
	if got.Stats24h.UptimePercent != 50 {
		t.Errorf("uptime = %v, want 50", got.Stats24h.UptimePercent)
	}
	if len(got.History) != 2 || !got.History[0].Up {
		t.Errorf("history should be oldest first, got %+v", got.History)
	}
}

func TestDeleteSite(t *testing.T) {
	h, st, sched := setup(t)
	site, _ := st.AddSite(context.Background(), "Example", "https://example.com", 60)
	path := "/api/sites/" + strconv.FormatInt(site.ID, 10)

	if rec := do(t, h, "DELETE", path, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status %d", rec.Code)
	}
	if len(sched.stopped) != 1 {
		t.Error("deleting a site should stop monitoring it")
	}
	if rec := do(t, h, "GET", path, ""); rec.Code != http.StatusNotFound {
		t.Errorf("get after delete: status %d, want 404", rec.Code)
	}
}

func TestBadIDs(t *testing.T) {
	h, _, _ := setup(t)
	if rec := do(t, h, "GET", "/api/sites/abc", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("non-numeric id: status %d, want 400", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/sites/999", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown id: status %d, want 404", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/sites/999/checks?limit=0", ""); rec.Code != http.StatusNotFound {
		t.Errorf("checks for unknown id: status %d, want 404", rec.Code)
	}
}

func TestHealth(t *testing.T) {
	h, _, _ := setup(t)
	if rec := do(t, h, "GET", "/healthz", ""); rec.Code != http.StatusOK {
		t.Errorf("healthz: status %d", rec.Code)
	}
}
