// Package monitor checks sites concurrently: each site gets its own goroutine
// that wakes up on a ticker, makes an HTTP request and records the result.
package monitor

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/ArhamC/uptime-monitor/internal/alert"
	"github.com/ArhamC/uptime-monitor/internal/store"
)

// FailureThreshold is how many failed checks in a row it takes to call a site
// down. Requiring more than one avoids alerts for a single network blip.
const FailureThreshold = 2

// Recorder is where check results go. *store.Store satisfies it; tests can
// pass a fake. Small interfaces like this are idiomatic Go.
type Recorder interface {
	AddCheck(ctx context.Context, c store.Check) error
}

// Alerter is told when a site goes down or recovers. *alert.Dispatcher satisfies it.
type Alerter interface {
	SiteChanged(site store.Site, e alert.Event)
}

// Checker performs a single HTTP check.
type Checker struct {
	Client *http.Client
}

// NewChecker returns a Checker whose requests give up after timeout. With
// publicOnly set, it refuses to connect to private and internal addresses
// (see safedial.go); turn that on whenever strangers can add sites.
func NewChecker(timeout time.Duration, publicOnly bool) *Checker {
	client := &http.Client{Timeout: timeout}
	if publicOnly {
		client.Transport = safeTransport()
	}
	return &Checker{Client: client}
}

// Check requests url once. A site is "up" if it answers with a status below 400.
func (c *Checker) Check(ctx context.Context, siteID int64, url string) store.Check {
	result := store.Check{SiteID: siteID, CheckedAt: time.Now().UTC()}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	req.Header.Set("User-Agent", "uptime-monitor/1.0")

	start := time.Now()
	resp, err := c.Client.Do(req)
	result.ResponseMS = time.Since(start).Milliseconds()
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer resp.Body.Close()
	// Drain a little of the body so the connection can be reused.
	_, _ = io.CopyN(io.Discard, resp.Body, 64*1024)

	result.StatusCode = resp.StatusCode
	result.Up = resp.StatusCode < 400
	if !result.Up {
		result.Error = resp.Status
	}
	return result
}

// Manager runs one monitoring goroutine per site and can start or stop them
// while the program is running.
type Manager struct {
	checker  *Checker
	recorder Recorder
	alerter  Alerter // may be nil
	logger   *slog.Logger

	mu      sync.Mutex // guards workers
	workers map[int64]context.CancelFunc
	wg      sync.WaitGroup
	ctx     context.Context // parent of every worker; cancelled on shutdown
}

// NewManager creates a Manager. Cancelling ctx stops every worker.
// alerter may be nil to turn alerts off.
func NewManager(ctx context.Context, checker *Checker, recorder Recorder, alerter Alerter, logger *slog.Logger) *Manager {
	return &Manager{
		checker:  checker,
		recorder: recorder,
		alerter:  alerter,
		logger:   logger,
		workers:  make(map[int64]context.CancelFunc),
		ctx:      ctx,
	}
}

// Start begins monitoring a site. Starting a site that is already running
// restarts it, so changed settings take effect.
func (m *Manager) Start(site store.Site) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if cancel, ok := m.workers[site.ID]; ok {
		cancel()
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.workers[site.ID] = cancel

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.run(ctx, site)
	}()
}

// Stop ends monitoring of a site. It is safe to call for unknown IDs.
func (m *Manager) Stop(siteID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cancel, ok := m.workers[siteID]; ok {
		cancel()
		delete(m.workers, siteID)
	}
}

// Running reports how many sites are being monitored.
func (m *Manager) Running() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.workers)
}

// Wait blocks until every worker has exited (after the parent ctx is cancelled).
func (m *Manager) Wait() { m.wg.Wait() }

// run is the loop each worker goroutine executes.
func (m *Manager) run(ctx context.Context, site store.Site) {
	interval := time.Duration(site.Interval) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Each worker keeps its own status, so no locking is needed.
	var status siteStatus
	check := func() {
		result, ok := m.checkOnce(ctx, site)
		if !ok {
			return
		}
		if ev, changed := status.update(result); changed && m.alerter != nil {
			ev.SiteName, ev.SiteURL = site.Name, site.URL
			m.alerter.SiteChanged(site, ev)
		}
	}

	check() // check right away instead of waiting a full interval
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		}
	}
}

func (m *Manager) checkOnce(ctx context.Context, site store.Site) (store.Check, bool) {
	result := m.checker.Check(ctx, site.ID, site.URL)
	if ctx.Err() != nil {
		return result, false // stopped mid-request; don't record a bogus failure
	}
	if err := m.recorder.AddCheck(ctx, result); err != nil {
		m.logger.Error("saving check failed", "site", site.Name, "err", err)
	}
	if !result.Up {
		m.logger.Warn("check failed", "site", site.Name, "url", site.URL, "err", result.Error)
	}
	return result, true
}

// siteStatus is a small state machine that turns a stream of check results
// into "went down" and "came back up" events.
type siteStatus struct {
	down         bool      // currently considered down (alert sent)
	failures     int       // consecutive failed checks
	firstFailure time.Time // when the current run of failures began
}

// update records one result and returns an event when the status changes.
func (s *siteStatus) update(c store.Check) (alert.Event, bool) {
	if c.Up {
		wasDown := s.down
		downSince := s.firstFailure
		*s = siteStatus{}
		if wasDown {
			return alert.Event{Down: false, At: c.CheckedAt, Downtime: c.CheckedAt.Sub(downSince)}, true
		}
		return alert.Event{}, false
	}

	if s.failures == 0 {
		s.firstFailure = c.CheckedAt
	}
	s.failures++
	if !s.down && s.failures >= FailureThreshold {
		s.down = true
		return alert.Event{Down: true, At: c.CheckedAt, Reason: c.Error}, true
	}
	return alert.Event{}, false
}
