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

func newTestUser(t *testing.T, s *Store, email string) User {
	t.Helper()
	u, err := s.CreateUser(context.Background(), email, "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return u
}

func TestSiteCRUD(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	u := newTestUser(t, s, "a@example.com")

	site, err := s.AddSite(ctx, u.ID, "Example", "https://example.com", 60)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if site.ID == 0 {
		t.Fatal("expected an ID to be assigned")
	}

	got, err := s.GetSite(ctx, site.ID, u.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Name != "Example" || got.URL != "https://example.com" || got.Interval != 60 || got.UserID != u.ID {
		t.Errorf("got %+v", got)
	}

	sites, err := s.ListSites(ctx, u.ID)
	if err != nil || len(sites) != 1 {
		t.Fatalf("list: %v, %d sites", err, len(sites))
	}

	if err := s.DeleteSite(ctx, site.ID, u.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.GetSite(ctx, site.ID, u.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("after delete: want ErrNotFound, got %v", err)
	}
	if err := s.DeleteSite(ctx, site.ID, u.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: want ErrNotFound, got %v", err)
	}
}

func TestSitesAreScopedToTheirOwner(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	alice := newTestUser(t, s, "alice@example.com")
	bob := newTestUser(t, s, "bob@example.com")
	site, _ := s.AddSite(ctx, alice.ID, "Alice's", "https://example.com", 60)

	if _, err := s.GetSite(ctx, site.ID, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob read alice's site: err = %v", err)
	}
	if err := s.DeleteSite(ctx, site.ID, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob deleted alice's site: err = %v", err)
	}
	if sites, _ := s.ListSites(ctx, bob.ID); len(sites) != 0 {
		t.Errorf("bob sees %d sites, want 0", len(sites))
	}
	if all, _ := s.ListAllSites(ctx); len(all) != 1 {
		t.Errorf("ListAllSites = %d, want 1", len(all))
	}
}

func TestUsersAndSessions(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	u := newTestUser(t, s, "Me@Example.com")

	if _, err := s.CreateUser(ctx, "me@example.com", "x"); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("duplicate email (different case): err = %v, want ErrEmailTaken", err)
	}

	got, hash, err := s.UserByEmail(ctx, "me@example.com")
	if err != nil || got.ID != u.ID || hash != "hash" {
		t.Errorf("UserByEmail = %+v, %q, %v", got, hash, err)
	}

	if err := s.CreateSession(ctx, "tok", u.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.UserBySession(ctx, "tok"); err != nil || got.ID != u.ID {
		t.Errorf("UserBySession = %+v, %v", got, err)
	}

	_ = s.CreateSession(ctx, "old", u.ID, time.Now().Add(-time.Minute))
	if _, err := s.UserBySession(ctx, "old"); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired session: err = %v, want ErrNotFound", err)
	}

	_ = s.DeleteSession(ctx, "tok")
	if _, err := s.UserBySession(ctx, "tok"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted session: err = %v, want ErrNotFound", err)
	}
}

func TestFirstUserAdoptsSitesFromBeforeAccounts(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	// A site saved by the old version, before sites had owners.
	if _, err := s.db.Exec(`INSERT INTO sites (name, url, interval_seconds, created_at) VALUES ('Old', 'https://example.com', 60, 0)`); err != nil {
		t.Fatal(err)
	}
	u := newTestUser(t, s, "first@example.com")
	if sites, _ := s.ListSites(ctx, u.ID); len(sites) != 1 {
		t.Errorf("first user should own the old site, has %d sites", len(sites))
	}
}

func TestSeedDemoSites(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	added, err := s.SeedDemoSites(ctx)
	if err != nil || len(added) != len(DemoSites) {
		t.Fatalf("first seed: added %d, err %v", len(added), err)
	}
	again, _ := s.SeedDemoSites(ctx)
	if len(again) != 0 {
		t.Errorf("second seed added %d sites, want 0", len(again))
	}
	if public, _ := s.ListPublicSites(ctx); len(public) != len(DemoSites) {
		t.Errorf("public sites = %d, want %d", len(public), len(DemoSites))
	}

	// Public sites must not be handed to the first user, or show up in their
	// list, or be deletable by them.
	u := newTestUser(t, s, "first@example.com")
	if mine, _ := s.ListSites(ctx, u.ID); len(mine) != 0 {
		t.Errorf("user owns %d public sites, want 0", len(mine))
	}
	if err := s.DeleteSite(ctx, added[0].ID, u.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("user deleted a public site: err = %v", err)
	}
}

func TestAlertSettings(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	u := newTestUser(t, s, "a@example.com")

	if err := s.UpdateAlertSettings(ctx, u.ID, "https://discord.com/api/webhooks/1/x", "ops@example.com"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.UserByID(ctx, u.ID)
	if got.DiscordWebhook != "https://discord.com/api/webhooks/1/x" || got.AlertEmail != "ops@example.com" {
		t.Errorf("settings not saved: %+v", got)
	}
}

func TestChecksAndStats(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	u := newTestUser(t, s, "a@example.com")
	site, _ := s.AddSite(ctx, u.ID, "Example", "https://example.com", 60)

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
	u := newTestUser(t, s, "a@example.com")
	site, _ := s.AddSite(context.Background(), u.ID, "Empty", "https://example.com", 60)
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
	u := newTestUser(t, s, "a@example.com")
	site, _ := s.AddSite(ctx, u.ID, "Example", "https://example.com", 60)
	_ = s.AddCheck(ctx, Check{SiteID: site.ID, CheckedAt: time.Now(), Up: true})

	if err := s.DeleteSite(ctx, site.ID, u.ID); err != nil {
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
	u := newTestUser(t, s, "a@example.com")
	site, _ := s.AddSite(ctx, u.ID, "Example", "https://example.com", 60)
	now := time.Now()
	_ = s.AddCheck(ctx, Check{SiteID: site.ID, CheckedAt: now.Add(-48 * time.Hour), Up: true})
	_ = s.AddCheck(ctx, Check{SiteID: site.ID, CheckedAt: now, Up: true})

	n, err := s.PruneBefore(ctx, now.Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("prune: deleted %d, err %v; want 1", n, err)
	}
}
