package store

import (
	"context"
	"fmt"
)

// DemoSite is a well-known website shown on the public homepage.
type DemoSite struct {
	Name string
	URL  string
}

// DemoSites are checked once a minute so visitors see the monitor working
// without having to sign up.
var DemoSites = []DemoSite{
	{"Google", "https://www.google.com"},
	{"GitHub", "https://github.com"},
	{"Wikipedia", "https://www.wikipedia.org"},
	{"Cloudflare", "https://www.cloudflare.com"},
	{"Go", "https://go.dev"},
	{"Rust", "https://www.rust-lang.org"},
	{"Python", "https://www.python.org"},
	{"MDN Web Docs", "https://developer.mozilla.org"},
	{"Node.js", "https://nodejs.org"},
	{"Hacker News", "https://news.ycombinator.com"},
	{"Docker Hub", "https://hub.docker.com"},
	{"Microsoft", "https://www.microsoft.com"},
}

const demoInterval = 60

// SeedDemoSites adds the demo sites if there are no public sites yet, and
// returns the sites it added. Running it again does nothing.
func (s *Store) SeedDemoSites(ctx context.Context) ([]Site, error) {
	existing, err := s.ListPublicSites(ctx)
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return nil, nil
	}
	var added []Site
	for _, d := range DemoSites {
		site, err := s.AddPublicSite(ctx, d.Name, d.URL, demoInterval)
		if err != nil {
			return nil, fmt.Errorf("seed %s: %w", d.Name, err)
		}
		added = append(added, site)
	}
	return added, nil
}
