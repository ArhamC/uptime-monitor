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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArhamC/uptime-monitor/internal/alert"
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
	defer f.mu.Unlock()
	f.started = append(f.started, s.ID)
}

func (f *fakeScheduler) Stop(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, id)
}

// fakeAlerts pretends to send test alerts.
type fakeAlerts struct {
	email bool
	sent  int
}

func (f *fakeAlerts) EmailEnabled() bool { return f.email }

func (f *fakeAlerts) SendTest(_ context.Context, u store.User) error {
	if u.DiscordWebhook == "" && u.AlertEmail == "" {
		return alert.ErrNoChannels
	}
	f.sent++
	return nil
}

// fakeChecker answers instantly: any URL containing "down" is down.
type fakeChecker struct{ urls []string }

func (f *fakeChecker) Check(_ context.Context, _ int64, url string) store.Check {
	f.urls = append(f.urls, url)
	if strings.Contains(url, "down") {
		return store.Check{Up: false, StatusCode: 503, Error: "503 Service Unavailable", CheckedAt: time.Now()}
	}
	return store.Check{Up: true, StatusCode: 200, ResponseMS: 42, CheckedAt: time.Now()}
}

type testEnv struct {
	checker *fakeChecker
	h       http.Handler
	store   *store.Store
	sched   *fakeScheduler
	alerts  *fakeAlerts
}

func setup(t *testing.T, opts ...Options) *testEnv {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	o := Options{AllowSignup: true}
	if len(opts) > 0 {
		o = opts[0]
	}
	sched := &fakeScheduler{}
	alerts := &fakeAlerts{email: true}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	checker := &fakeChecker{}
	h := New(Deps{Store: st, Scheduler: sched, Alerts: alerts, Checker: checker, Logger: logger}, o)
	return &testEnv{h: h, store: st, sched: sched, alerts: alerts, checker: checker}
}

// do sends a request, with a session cookie if one is given.
func (e *testEnv) do(t *testing.T, cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(method, path, r)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// signUp registers an account and returns its session cookie.
func (e *testEnv) signUp(t *testing.T, email string) *http.Cookie {
	t.Helper()
	rec := e.do(t, nil, "POST", "/api/auth/register", `{"email":"`+email+`","password":"correct horse"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register %s: status %d, body %s", email, rec.Code, rec.Body)
	}
	return sessionFrom(t, rec)
}

func sessionFrom(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			if !c.HttpOnly {
				t.Error("session cookie must be HttpOnly")
			}
			return c
		}
	}
	t.Fatal("no session cookie set")
	return nil
}

// ---------- auth ----------

func TestRegisterLoginLogout(t *testing.T) {
	e := setup(t)
	e.signUp(t, "me@example.com")

	rec := e.do(t, nil, "POST", "/api/auth/login", `{"email":"ME@example.com","password":"correct horse"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("login: status %d, body %s", rec.Code, rec.Body)
	}
	cookie := sessionFrom(t, rec)

	if rec := e.do(t, cookie, "GET", "/api/auth/me", ""); rec.Code != http.StatusOK {
		t.Fatalf("me: status %d", rec.Code)
	}
	if rec := e.do(t, cookie, "POST", "/api/auth/logout", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("logout: status %d", rec.Code)
	}
	if rec := e.do(t, cookie, "GET", "/api/auth/me", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("me after logout: status %d, want 401", rec.Code)
	}
}

func TestLoginFailures(t *testing.T) {
	e := setup(t)
	e.signUp(t, "me@example.com")
	for name, body := range map[string]string{
		"wrong password": `{"email":"me@example.com","password":"wrong password"}`,
		"unknown email":  `{"email":"nobody@example.com","password":"correct horse"}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := e.do(t, nil, "POST", "/api/auth/login", body)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("status %d, want 401", rec.Code)
			}
		})
	}
}

func TestRegisterValidation(t *testing.T) {
	e := setup(t)
	e.signUp(t, "taken@example.com")
	cases := map[string]struct {
		body string
		want int
	}{
		"bad email":      {`{"email":"not-an-email","password":"correct horse"}`, http.StatusBadRequest},
		"short password": {`{"email":"a@example.com","password":"short"}`, http.StatusBadRequest},
		"email taken":    {`{"email":"taken@example.com","password":"correct horse"}`, http.StatusConflict},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if rec := e.do(t, nil, "POST", "/api/auth/register", tc.body); rec.Code != tc.want {
				t.Errorf("status %d, want %d (body %s)", rec.Code, tc.want, rec.Body)
			}
		})
	}
}

func TestSignupCanBeDisabled(t *testing.T) {
	e := setup(t, Options{AllowSignup: false})
	rec := e.do(t, nil, "POST", "/api/auth/register", `{"email":"a@example.com","password":"correct horse"}`)
	if rec.Code != http.StatusForbidden {
		t.Errorf("status %d, want 403", rec.Code)
	}
}

func TestLoginIsRateLimited(t *testing.T) {
	e := setup(t)
	body := `{"email":"a@example.com","password":"guess1234"}`
	for i := 0; i < 10; i++ {
		e.do(t, nil, "POST", "/api/auth/login", body)
	}
	if rec := e.do(t, nil, "POST", "/api/auth/login", body); rec.Code != http.StatusTooManyRequests {
		t.Errorf("11th attempt: status %d, want 429", rec.Code)
	}
}

func TestSitesRequireLogin(t *testing.T) {
	e := setup(t)
	if rec := e.do(t, nil, "GET", "/api/sites", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", rec.Code)
	}
	bogus := &http.Cookie{Name: sessionCookie, Value: "made-up"}
	if rec := e.do(t, bogus, "GET", "/api/sites", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("fake session: status %d, want 401", rec.Code)
	}
}

// ---------- sites ----------

func TestCreateAndListSites(t *testing.T) {
	e := setup(t)
	me := e.signUp(t, "me@example.com")

	rec := e.do(t, me, "POST", "/api/sites", `{"name":"Example","url":"https://example.com","interval_seconds":30}`)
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
	if len(e.sched.started) != 1 || e.sched.started[0] != created.ID {
		t.Errorf("creating a site should start monitoring it, started = %v", e.sched.started)
	}

	rec = e.do(t, me, "GET", "/api/sites", "")
	var sites []SiteStatus
	if err := json.NewDecoder(rec.Body).Decode(&sites); err != nil {
		t.Fatal(err)
	}
	if len(sites) != 1 || sites[0].Status != "pending" || sites[0].Name != "Example" {
		t.Errorf("list = %+v", sites)
	}
}

func TestUsersOnlySeeTheirOwnSites(t *testing.T) {
	e := setup(t)
	alice := e.signUp(t, "alice@example.com")
	bob := e.signUp(t, "bob@example.com")

	rec := e.do(t, alice, "POST", "/api/sites", `{"name":"Alice's","url":"https://example.com"}`)
	var site store.Site
	_ = json.NewDecoder(rec.Body).Decode(&site)
	path := "/api/sites/" + strconv.FormatInt(site.ID, 10)

	rec = e.do(t, bob, "GET", "/api/sites", "")
	var sites []SiteStatus
	_ = json.NewDecoder(rec.Body).Decode(&sites)
	if len(sites) != 0 {
		t.Errorf("bob sees %d sites, want 0", len(sites))
	}
	if rec := e.do(t, bob, "GET", path, ""); rec.Code != http.StatusNotFound {
		t.Errorf("bob reading alice's site: status %d, want 404", rec.Code)
	}
	if rec := e.do(t, bob, "DELETE", path, ""); rec.Code != http.StatusNotFound {
		t.Errorf("bob deleting alice's site: status %d, want 404", rec.Code)
	}
}

func TestCreateDefaultsInterval(t *testing.T) {
	e := setup(t)
	me := e.signUp(t, "me@example.com")
	rec := e.do(t, me, "POST", "/api/sites", `{"name":"Example","url":"https://example.com"}`)
	var created store.Site
	_ = json.NewDecoder(rec.Body).Decode(&created)
	if created.Interval != defaultInterval {
		t.Errorf("interval = %d, want default %d", created.Interval, defaultInterval)
	}
}

func TestCreateValidation(t *testing.T) {
	e := setup(t)
	me := e.signUp(t, "me@example.com")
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
			rec := e.do(t, me, "POST", "/api/sites", body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status %d, want 400 (body %s)", rec.Code, rec.Body)
			}
		})
	}
}

func TestSiteStatusFromChecks(t *testing.T) {
	e := setup(t)
	me := e.signUp(t, "me@example.com")
	ctx := context.Background()
	user, _, _ := e.store.UserByEmail(ctx, "me@example.com")
	site, _ := e.store.AddSite(ctx, user.ID, "Example", "https://example.com", 60)
	now := time.Now()
	_ = e.store.AddCheck(ctx, store.Check{SiteID: site.ID, CheckedAt: now.Add(-2 * time.Minute), Up: true, StatusCode: 200, ResponseMS: 120})
	_ = e.store.AddCheck(ctx, store.Check{SiteID: site.ID, CheckedAt: now.Add(-time.Minute), Up: false, StatusCode: 503, Error: "503 Service Unavailable"})

	rec := e.do(t, me, "GET", "/api/sites/"+strconv.FormatInt(site.ID, 10), "")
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
	e := setup(t)
	me := e.signUp(t, "me@example.com")
	rec := e.do(t, me, "POST", "/api/sites", `{"name":"Example","url":"https://example.com"}`)
	var site store.Site
	_ = json.NewDecoder(rec.Body).Decode(&site)
	path := "/api/sites/" + strconv.FormatInt(site.ID, 10)

	if rec := e.do(t, me, "DELETE", path, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status %d", rec.Code)
	}
	if len(e.sched.stopped) != 1 {
		t.Error("deleting a site should stop monitoring it")
	}
	if rec := e.do(t, me, "GET", path, ""); rec.Code != http.StatusNotFound {
		t.Errorf("get after delete: status %d, want 404", rec.Code)
	}
}

func TestBadIDs(t *testing.T) {
	e := setup(t)
	me := e.signUp(t, "me@example.com")
	if rec := e.do(t, me, "GET", "/api/sites/abc", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("non-numeric id: status %d, want 400", rec.Code)
	}
	if rec := e.do(t, me, "GET", "/api/sites/999", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown id: status %d, want 404", rec.Code)
	}
}

// ---------- public homepage ----------

func TestPublicSitesNeedNoLoginAndAreSearchable(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	_, _ = e.store.AddPublicSite(ctx, "GitHub", "https://github.com", 60)
	_, _ = e.store.AddPublicSite(ctx, "Go", "https://go.dev", 60)

	list := func(path string) []SiteStatus {
		t.Helper()
		rec := e.do(t, nil, "GET", path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
		var sites []SiteStatus
		_ = json.NewDecoder(rec.Body).Decode(&sites)
		return sites
	}

	if got := list("/api/public/sites"); len(got) != 2 {
		t.Errorf("all: %d sites, want 2", len(got))
	}
	if got := list("/api/public/sites?q=GIT"); len(got) != 1 || got[0].Name != "GitHub" {
		t.Errorf("q=GIT: %+v", got)
	}
	if got := list("/api/public/sites?q=go.dev"); len(got) != 1 || got[0].Name != "Go" {
		t.Errorf("q=go.dev (matches URL): %+v", got)
	}
	if got := list("/api/public/sites?q=nothing"); len(got) != 0 {
		t.Errorf("q=nothing: %d sites, want 0", len(got))
	}
}

func TestPublicSitesDontIncludePrivateOnes(t *testing.T) {
	e := setup(t)
	me := e.signUp(t, "me@example.com")
	e.do(t, me, "POST", "/api/sites", `{"name":"My secret site","url":"https://example.com"}`)

	rec := e.do(t, nil, "GET", "/api/public/sites", "")
	if strings.Contains(rec.Body.String(), "secret") {
		t.Error("a user's own site leaked onto the public homepage")
	}
}

func TestCheckNow(t *testing.T) {
	e := setup(t)

	rec := e.do(t, nil, "POST", "/api/check", `{"url":"example.com"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body)
	}
	var got CheckResult
	_ = json.NewDecoder(rec.Body).Decode(&got)
	if !got.Up || got.URL != "https://example.com" || got.ResponseMS != 42 {
		t.Errorf("result = %+v (a bare domain should become https://)", got)
	}

	rec = e.do(t, nil, "POST", "/api/check", `{"url":"https://down.example.com"}`)
	_ = json.NewDecoder(rec.Body).Decode(&got)
	if got.Up || got.Error == "" {
		t.Errorf("down site: %+v", got)
	}

	for _, bad := range []string{`{"url":""}`, `{"url":"hello"}`, `{"url":"ftp://example.com"}`} {
		if rec := e.do(t, nil, "POST", "/api/check", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", bad, rec.Code)
		}
	}
}

func TestCheckNowIsRateLimited(t *testing.T) {
	e := setup(t)
	for i := 0; i < 20; i++ {
		e.do(t, nil, "POST", "/api/check", `{"url":"example.com"}`)
	}
	if rec := e.do(t, nil, "POST", "/api/check", `{"url":"example.com"}`); rec.Code != http.StatusTooManyRequests {
		t.Errorf("21st check: status %d, want 429", rec.Code)
	}
}

// ---------- settings ----------

func TestAlertSettings(t *testing.T) {
	e := setup(t)
	me := e.signUp(t, "me@example.com")

	// Nothing set up yet: a test alert explains what to do.
	if rec := e.do(t, me, "POST", "/api/settings/test", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("test with no channels: status %d, want 400", rec.Code)
	}

	body := `{"discord_webhook":"https://discord.com/api/webhooks/1/abc","alert_email":"Ops@Example.com"}`
	if rec := e.do(t, me, "PUT", "/api/settings", body); rec.Code != http.StatusOK {
		t.Fatalf("save: status %d, body %s", rec.Code, rec.Body)
	}

	rec := e.do(t, me, "GET", "/api/settings", "")
	var got settingsResponse
	_ = json.NewDecoder(rec.Body).Decode(&got)
	if got.DiscordWebhook != "https://discord.com/api/webhooks/1/abc" || got.AlertEmail != "ops@example.com" || !got.EmailAvailable {
		t.Errorf("settings = %+v", got)
	}

	if rec := e.do(t, me, "POST", "/api/settings/test", ""); rec.Code != http.StatusOK || e.alerts.sent != 1 {
		t.Errorf("test alert: status %d, sent %d", rec.Code, e.alerts.sent)
	}
}

func TestAlertSettingsValidation(t *testing.T) {
	e := setup(t)
	me := e.signUp(t, "me@example.com")
	for name, body := range map[string]string{
		"not discord": `{"discord_webhook":"https://evil.example/api/webhooks/1/abc","alert_email":""}`,
		"bad email":   `{"discord_webhook":"","alert_email":"nope"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if rec := e.do(t, me, "PUT", "/api/settings", body); rec.Code != http.StatusBadRequest {
				t.Errorf("status %d, want 400", rec.Code)
			}
		})
	}

	e.alerts.email = false
	rec := e.do(t, me, "PUT", "/api/settings", `{"discord_webhook":"","alert_email":"me@example.com"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("email when the server has no SMTP: status %d, want 400", rec.Code)
	}
}

func TestHealth(t *testing.T) {
	e := setup(t)
	if rec := e.do(t, nil, "GET", "/healthz", ""); rec.Code != http.StatusOK {
		t.Errorf("healthz: status %d", rec.Code)
	}
}
