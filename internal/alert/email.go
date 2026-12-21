package alert

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// SMTPConfig is how to reach the mail server that sends alert emails.
// Most providers (Gmail, SendGrid, Mailgun, Resend...) accept port 587,
// where Go's net/smtp upgrades the connection to TLS automatically.
type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
}

// Mailer sends alert emails.
type Mailer struct {
	cfg SMTPConfig
	// send is smtp.SendMail; tests swap it out to capture messages.
	send func(addr string, a smtp.Auth, from string, to []string, msg []byte) error
}

// NewMailer returns a Mailer, or nil when no SMTP host is configured
// (email alerts are then simply turned off).
func NewMailer(cfg SMTPConfig) (*Mailer, error) {
	if cfg.Host == "" {
		return nil, nil
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}
	if _, err := mail.ParseAddress(cfg.From); err != nil {
		return nil, fmt.Errorf("SMTP_FROM must be an email address: %w", err)
	}
	return &Mailer{cfg: cfg, send: smtp.SendMail}, nil
}

// Send emails one event to a single address.
func (m *Mailer) Send(to string, e Event) error {
	if m == nil {
		return errors.New("email alerts are not configured on this server")
	}
	addr, err := mail.ParseAddress(to)
	if err != nil {
		return fmt.Errorf("bad recipient: %w", err)
	}
	var auth smtp.Auth
	if m.cfg.Username != "" {
		auth = smtp.PlainAuth("", m.cfg.Username, m.cfg.Password, m.cfg.Host)
	}
	from, _ := mail.ParseAddress(m.cfg.From)
	server := net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port))
	return m.send(server, auth, from.Address, []string{addr.Address}, buildMessage(m.cfg.From, addr.Address, e))
}

// buildMessage formats a plain-text email (RFC 5322).
func buildMessage(from, to string, e Event) []byte {
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to + "\r\n")
	b.WriteString("Subject: " + oneLine(e.Title()) + "\r\n")
	b.WriteString("Date: " + e.At.Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(strings.ReplaceAll(e.Body(), "\n", "\r\n"))
	return []byte(b.String())
}
