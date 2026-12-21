package alert

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/ArhamC/uptime-monitor/internal/store"
)

// UserLookup finds the owner of a site. *store.Store satisfies it.
type UserLookup interface {
	UserByID(ctx context.Context, id int64) (store.User, error)
}

// Dispatcher routes events to whichever channels a site's owner has set up.
type Dispatcher struct {
	users   UserLookup
	discord *Discord
	mailer  *Mailer // nil when email isn't configured
	logger  *slog.Logger
	wg      sync.WaitGroup
}

// NewDispatcher creates a Dispatcher. mailer may be nil.
func NewDispatcher(users UserLookup, discord *Discord, mailer *Mailer, logger *slog.Logger) *Dispatcher {
	return &Dispatcher{users: users, discord: discord, mailer: mailer, logger: logger}
}

// EmailEnabled reports whether the server can send email.
func (d *Dispatcher) EmailEnabled() bool { return d.mailer != nil }

// SiteChanged sends an alert in the background, so a slow Discord or mail
// server never delays the next check.
func (d *Dispatcher) SiteChanged(site store.Site, e Event) {
	if site.UserID == 0 {
		return // public demo site: nobody to alert
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		user, err := d.users.UserByID(ctx, site.UserID)
		if err != nil {
			d.logger.Error("alert: owner lookup failed", "site", site.Name, "err", err)
			return
		}
		sent, err := d.send(ctx, user, e)
		if err != nil {
			d.logger.Error("alert: sending failed", "site", site.Name, "err", err)
		}
		if sent > 0 {
			d.logger.Info("alert sent", "site", site.Name, "down", e.Down, "channels", sent)
		}
	}()
}

// ErrNoChannels means the user hasn't set up anywhere to send alerts.
var ErrNoChannels = errors.New("add a Discord webhook or an email address first")

// SendTest sends a test alert right away and reports any failure, so the
// settings page can show whether the configuration works.
func (d *Dispatcher) SendTest(ctx context.Context, user store.User) error {
	if user.DiscordWebhook == "" && user.AlertEmail == "" {
		return ErrNoChannels
	}
	_, err := d.send(ctx, user, Event{Test: true, At: time.Now()})
	return err
}

// send delivers to every configured channel and reports how many succeeded;
// one failing doesn't stop the other.
func (d *Dispatcher) send(ctx context.Context, user store.User, e Event) (int, error) {
	sent := 0
	var errs []error
	if user.DiscordWebhook != "" {
		if err := d.discord.Send(ctx, user.DiscordWebhook, e); err != nil {
			errs = append(errs, err)
		} else {
			sent++
		}
	}
	if user.AlertEmail != "" && d.mailer != nil {
		if err := d.mailer.Send(user.AlertEmail, e); err != nil {
			errs = append(errs, err)
		} else {
			sent++
		}
	}
	return sent, errors.Join(errs...)
}

// Wait blocks until alerts that are still being sent have finished.
func (d *Dispatcher) Wait() { d.wg.Wait() }
