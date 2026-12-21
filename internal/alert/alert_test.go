package alert

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArhamC/uptime-monitor/internal/store"
)

func TestValidDiscordWebhook(t *testing.T) {
	cases := map[string]bool{
		"https://discord.com/api/webhooks/123/abc":      true,
		"https://discordapp.com/api/webhooks/123/abc":   true,
		"http://discord.com/api/webhooks/123/abc":       false, // not https
		"https://evil.com/api/webhooks/123/abc":         false,
		"https://discord.com.evil.com/api/webhooks/1/a": false,
		"https://discord.com/channels/123":              false,
		"https://user@discord.com/api/webhooks/123/abc": false,
		"https://discord.com:8443/api/webhooks/123/abc": false,
		"not a url": false,
		"":          false,
	}
	for raw, want := range cases {
		if got := ValidDiscordWebhook(raw); got != want {
			t.Errorf("ValidDiscordWebhook(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestDiscordSend(t *testing.T) {
	var got discordMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content type = %q", r.Header.Get("Content-Type"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	ev := Event{SiteName: "Shop", SiteURL: "https://shop.example", Down: true, Reason: "503 Service Unavailable", At: time.Now()}
	if err := NewDiscord().Send(context.Background(), srv.URL, ev); err != nil {
		t.Fatal(err)
	}
	if len(got.Embeds) != 1 {
		t.Fatalf("embeds = %d, want 1", len(got.Embeds))
	}
	e := got.Embeds[0]
	if e.Title != "Shop is DOWN" || e.Color != colorRed || e.Fields[0].Value != "503 Service Unavailable" {
		t.Errorf("embed = %+v", e)
	}
}

func TestDiscordSendReportsErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message": "Unknown Webhook"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	err := NewDiscord().Send(context.Background(), srv.URL, Event{Test: true, At: time.Now()})
	if err == nil || !strings.Contains(err.Error(), "Unknown Webhook") {
		t.Errorf("err = %v, want it to mention Discord's message", err)
	}
}

func TestMailerSend(t *testing.T) {
	m, err := NewMailer(SMTPConfig{Host: "smtp.example.com", Username: "u", Password: "p", From: "Uptime <alerts@example.com>"})
	if err != nil {
		t.Fatal(err)
	}
	var addr, from string
	var to []string
	var msg []byte
	m.send = func(a string, _ smtp.Auth, f string, t []string, b []byte) error {
		addr, from, to, msg = a, f, t, b
		return nil
	}

	ev := Event{SiteName: "Shop\r\nBcc: victim@example.com", SiteURL: "https://shop.example", Down: false, Downtime: 90 * time.Second, At: time.Now()}
	if err := m.Send("me@example.com", ev); err != nil {
		t.Fatal(err)
	}
	if addr != "smtp.example.com:587" || from != "alerts@example.com" || len(to) != 1 || to[0] != "me@example.com" {
		t.Errorf("addr=%q from=%q to=%v", addr, from, to)
	}
	text := string(msg)
	headers, body, _ := strings.Cut(text, "\r\n\r\n")
	if !strings.Contains(headers, "Subject: Shop Bcc: victim@example.com is back UP") {
		t.Errorf("subject should be one line, headers:\n%s", headers)
	}
	if strings.Contains(headers, "\r\nBcc:") {
		t.Error("a site name must not be able to inject an email header")
	}
	if !strings.Contains(body, "Down for: 1m 30s") {
		t.Errorf("body missing downtime:\n%s", body)
	}
}

func TestMailerDisabledWithoutHost(t *testing.T) {
	m, err := NewMailer(SMTPConfig{})
	if err != nil || m != nil {
		t.Fatalf("NewMailer with no host = %v, %v; want nil, nil", m, err)
	}
	if err := m.Send("me@example.com", Event{}); err == nil {
		t.Error("sending through a nil Mailer should explain that email is off")
	}
}

type fakeUsers map[int64]store.User

func (f fakeUsers) UserByID(_ context.Context, id int64) (store.User, error) {
	u, ok := f[id]
	if !ok {
		return store.User{}, store.ErrNotFound
	}
	return u, nil
}

func TestDispatcherSendsToSiteOwner(t *testing.T) {
	var mu sync.Mutex
	received := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		received++
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	users := fakeUsers{
		1: {ID: 1, DiscordWebhook: srv.URL},
		2: {ID: 2}, // no channels set up
	}
	d := NewDispatcher(users, NewDiscord(), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	d.SiteChanged(store.Site{UserID: 1, Name: "A"}, Event{Down: true, At: time.Now()})
	d.SiteChanged(store.Site{UserID: 2, Name: "B"}, Event{Down: true, At: time.Now()})
	d.Wait()

	if received != 1 {
		t.Errorf("webhook got %d alerts, want 1 (only user 1 has one set up)", received)
	}
	if err := d.SendTest(context.Background(), users[2]); !errors.Is(err, ErrNoChannels) {
		t.Errorf("test alert with no channels: err = %v, want ErrNoChannels", err)
	}
}

func TestFormatDuration(t *testing.T) {
	cases := map[time.Duration]string{
		45 * time.Second:                  "45s",
		3*time.Minute + 2*time.Second:     "3m 2s",
		2*time.Hour + 5*time.Minute + 9e9: "2h 5m",
	}
	for d, want := range cases {
		if got := FormatDuration(d); got != want {
			t.Errorf("FormatDuration(%v) = %q, want %q", d, got, want)
		}
	}
}
