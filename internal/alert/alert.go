// Package alert tells people when their sites go down or come back up,
// through a Discord webhook and/or email.
package alert

import (
	"fmt"
	"strings"
	"time"
)

// Event describes a change in a site's status.
type Event struct {
	SiteName string
	SiteURL  string
	Down     bool          // true: went down; false: recovered
	Reason   string        // why it's down, e.g. "503 Service Unavailable"
	At       time.Time     // when the change was detected
	Downtime time.Duration // for recoveries: how long it was down
	Test     bool          // a test alert sent from the settings page
}

// Title is a one-line summary, used as the email subject and Discord title.
func (e Event) Title() string {
	switch {
	case e.Test:
		return "Test alert from Uptime Monitor"
	case e.Down:
		return fmt.Sprintf("%s is DOWN", oneLine(e.SiteName))
	default:
		return fmt.Sprintf("%s is back UP", oneLine(e.SiteName))
	}
}

// Body is a plain-text description of the event.
func (e Event) Body() string {
	var b strings.Builder
	if e.Test {
		b.WriteString("Alerts are set up correctly. You'll get a message like this when one of your sites goes down or recovers.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Site: %s\nURL:  %s\n", e.SiteName, e.SiteURL)
	if e.Down {
		fmt.Fprintf(&b, "Reason: %s\n", e.Reason)
	} else if e.Downtime > 0 {
		fmt.Fprintf(&b, "Down for: %s\n", FormatDuration(e.Downtime))
	}
	fmt.Fprintf(&b, "Time: %s\n", e.At.UTC().Format("2006-01-02 15:04:05 MST"))
	return b.String()
}

// FormatDuration turns 1h23m45.6s into "1h 23m" and 45s into "45s".
func FormatDuration(d time.Duration) string {
	d = d.Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}

// oneLine strips line breaks so user-entered text can't add extra email
// headers or break formatting.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
