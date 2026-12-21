package monitor

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ArhamC/uptime-monitor/internal/alert"
	"github.com/ArhamC/uptime-monitor/internal/store"
)

func TestCheckerStatusCodes(t *testing.T) {
	tests := []struct {
		name   string
		status int
		wantUp bool
	}{
		{"ok", http.StatusOK, true},
		{"redirect target ok", http.StatusNoContent, true},
		{"not found", http.StatusNotFound, false},
		{"server error", http.StatusInternalServerError, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
			}))
			defer srv.Close()

			got := NewChecker(time.Second, false).Check(context.Background(), 1, srv.URL)
			if got.Up != tt.wantUp || got.StatusCode != tt.status {
				t.Errorf("got up=%v status=%d, want up=%v status=%d", got.Up, got.StatusCode, tt.wantUp, tt.status)
			}
			if !tt.wantUp && got.Error == "" {
				t.Error("a down result should explain why")
			}
		})
	}
}

func TestCheckerTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	got := NewChecker(100*time.Millisecond, false).Check(context.Background(), 1, srv.URL)
	if got.Up || got.Error == "" {
		t.Errorf("a slow site should be reported down with an error, got %+v", got)
	}
}

func TestCheckerUnreachable(t *testing.T) {
	got := NewChecker(time.Second, false).Check(context.Background(), 1, "http://127.0.0.1:1")
	if got.Up || got.Error == "" {
		t.Errorf("an unreachable site should be down, got %+v", got)
	}
}

// fakeRecorder collects checks in memory; the mutex makes it safe to use
// from several goroutines at once.
type fakeRecorder struct {
	mu     sync.Mutex
	checks []store.Check
}

func (f *fakeRecorder) AddCheck(_ context.Context, c store.Check) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks = append(f.checks, c)
	return nil
}

func (f *fakeRecorder) count(siteID int64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.checks {
		if c.SiteID == siteID {
			n++
		}
	}
	return n
}

func TestManagerChecksSitesConcurrently(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	rec := &fakeRecorder{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := NewManager(ctx, NewChecker(time.Second, false), rec, nil, logger)

	m.Start(store.Site{ID: 1, Name: "a", URL: srv.URL, Interval: 60})
	m.Start(store.Site{ID: 2, Name: "b", URL: srv.URL, Interval: 60})
	if m.Running() != 2 {
		t.Fatalf("running = %d, want 2", m.Running())
	}

	// Each worker checks immediately on start, so both should report soon.
	waitFor(t, func() bool { return rec.count(1) >= 1 && rec.count(2) >= 1 })

	m.Stop(1)
	if m.Running() != 1 {
		t.Errorf("running after stop = %d, want 1", m.Running())
	}

	cancel()
	done := make(chan struct{})
	go func() { m.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("workers did not exit after the context was cancelled")
	}
}

func TestStatusStateMachine(t *testing.T) {
	start := time.Now()
	at := func(sec int) time.Time { return start.Add(time.Duration(sec) * time.Second) }
	up := func(sec int) store.Check { return store.Check{Up: true, CheckedAt: at(sec)} }
	fail := func(sec int) store.Check { return store.Check{Up: false, CheckedAt: at(sec), Error: "503"} }

	var s siteStatus
	steps := []struct {
		check      store.Check
		wantChange bool
		wantDown   bool
	}{
		{up(0), false, false},
		{fail(10), false, false}, // one failure isn't enough
		{up(20), false, false},   // blip over, no alert
		{fail(30), false, false},
		{fail(40), true, true},   // second failure in a row: DOWN
		{fail(50), false, false}, // still down, don't repeat
		{up(60), true, false},    // RECOVERED
		{up(70), false, false},
	}
	for i, step := range steps {
		ev, changed := s.update(step.check)
		if changed != step.wantChange {
			t.Fatalf("step %d: changed = %v, want %v", i, changed, step.wantChange)
		}
		if changed && ev.Down != step.wantDown {
			t.Fatalf("step %d: down = %v, want %v", i, ev.Down, step.wantDown)
		}
		if changed && !ev.Down && ev.Downtime != 30*time.Second {
			// Down from the first failure (30s) until recovery (60s).
			t.Errorf("step %d: downtime = %v, want 30s", i, ev.Downtime)
		}
	}
}

type fakeAlerter struct {
	mu     sync.Mutex
	events []alert.Event
}

func (f *fakeAlerter) SiteChanged(_ store.Site, e alert.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, e)
}

func (f *fakeAlerter) list() []alert.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]alert.Event(nil), f.events...)
}

func TestManagerAlertsWhenSiteGoesDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	alerter := &fakeAlerter{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := NewManager(ctx, NewChecker(time.Second, false), &fakeRecorder{}, alerter, logger)

	// Interval 1s: first check is immediate, the second a second later.
	m.Start(store.Site{ID: 1, Name: "Shop", URL: srv.URL, Interval: 1})
	waitFor(t, func() bool { return len(alerter.list()) == 1 })

	ev := alerter.list()[0]
	if !ev.Down || ev.SiteName != "Shop" || ev.Reason != "503 Service Unavailable" {
		t.Errorf("event = %+v", ev)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}
