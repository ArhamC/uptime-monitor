package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSiteCRUD(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	site, err := s.AddSite(ctx, "Example", "https://example.com", 60)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if site.ID == 0 {
		t.Fatal("expected an ID to be assigned")
	}

	got, err := s.GetSite(ctx, site.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Name != "Example" || got.URL != "https://example.com" || got.Interval != 60 {
		t.Errorf("got %+v", got)
	}

	sites, err := s.ListSites(ctx)
	if err != nil || len(sites) != 1 {
		t.Fatalf("list: %v, %d sites", err, len(sites))
	}

	if err := s.DeleteSite(ctx, site.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.GetSite(ctx, site.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("after delete: want ErrNotFound, got %v", err)
	}
	if err := s.DeleteSite(ctx, site.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: want ErrNotFound, got %v", err)
	}
}

func TestChecksAndStats(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	site, _ := s.AddSite(ctx, "Example", "https://example.com", 60)

	now := time.Now()
	// 3 up (100, 200, 300 ms) and 1 down, oldest first.
	inputs := []Check{
		{Up: true, StatusCode: 200, ResponseMS: 100},
		{Up: true, StatusCode: 200, ResponseMS: 200},
		{Up: false, StatusCode: 500, ResponseMS: 900, Error: "500 Internal Server Error"},
		{Up: true, StatusCode: 200, ResponseMS: 300},
	}
	for i, c := range inputs {
		c.SiteID = site.ID
		c.CheckedAt = now.Add(time.Duration(i-len(inputs)) * time.Minute)
		if err := s.AddCheck(ctx, c); err != nil {
			t.Fatalf("add check: %v", err)
		}
	}

	recent, err := s.RecentChecks(ctx, site.ID, 2)
	if err != nil {
		t.Fatalf("recent: %v", err)
	}
	if len(recent) != 2 || recent[0].ResponseMS != 300 || !recent[1].CheckedAt.Before(recent[0].CheckedAt) {
		t.Errorf("recent checks should be newest first, got %+v", recent)
	}

	stats, err := s.StatsSince(ctx, site.ID, now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.TotalChecks != 4 {
		t.Errorf("total = %d, want 4", stats.TotalChecks)
	}
	if stats.UptimePercent != 75 {
		t.Errorf("uptime = %v, want 75", stats.UptimePercent)
	}
	// The average only counts successful checks: (100+200+300)/3.
	if stats.AvgResponseMS != 200 {
		t.Errorf("avg = %v, want 200", stats.AvgResponseMS)
	}
}

func TestStatsWithNoChecks(t *testing.T) {
	s := newTestStore(t)
	site, _ := s.AddSite(context.Background(), "Empty", "https://example.com", 60)
	stats, err := s.StatsSince(context.Background(), site.ID, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats != (Stats{}) {
		t.Errorf("want zero stats, got %+v", stats)
	}
}

func TestDeleteSiteRemovesChecks(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	site, _ := s.AddSite(ctx, "Example", "https://example.com", 60)
	_ = s.AddCheck(ctx, Check{SiteID: site.ID, CheckedAt: time.Now(), Up: true})

	if err := s.DeleteSite(ctx, site.ID); err != nil {
		t.Fatal(err)
	}
	checks, _ := s.RecentChecks(ctx, site.ID, 10)
	if len(checks) != 0 {
		t.Errorf("checks should be deleted with their site, %d left", len(checks))
	}
}

func TestPruneBefore(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	site, _ := s.AddSite(ctx, "Example", "https://example.com", 60)
	now := time.Now()
	_ = s.AddCheck(ctx, Check{SiteID: site.ID, CheckedAt: now.Add(-48 * time.Hour), Up: true})
	_ = s.AddCheck(ctx, Check{SiteID: site.ID, CheckedAt: now, Up: true})

	n, err := s.PruneBefore(ctx, now.Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("prune: deleted %d, err %v; want 1", n, err)
	}
}
