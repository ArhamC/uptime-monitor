package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	colorRed   = 0xF85149
	colorGreen = 0x2EA043
	colorBlue  = 0x4C8DFF
)

// ValidDiscordWebhook reports whether raw looks like a Discord webhook URL.
// Only Discord's own hosts are accepted, so the server can't be tricked into
// posting to arbitrary addresses.
func ValidDiscordWebhook(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch u.Hostname() {
	case "discord.com", "discordapp.com", "ptb.discord.com", "canary.discord.com":
	default:
		return false
	}
	return strings.HasPrefix(u.Path, "/api/webhooks/")
}

// Discord posts events to Discord webhooks.
type Discord struct {
	Client *http.Client
}

// NewDiscord returns a Discord sender with a sensible timeout.
func NewDiscord() *Discord {
	return &Discord{Client: &http.Client{Timeout: 10 * time.Second}}
}

type discordMessage struct {
	Embeds []discordEmbed `json:"embeds"`
}

type discordEmbed struct {
	Title       string         `json:"title"`
	URL         string         `json:"url,omitempty"`
	Description string         `json:"description"`
	Color       int            `json:"color"`
	Timestamp   string         `json:"timestamp"`
	Fields      []discordField `json:"fields,omitempty"`
}

type discordField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

// Send posts one event to webhookURL as a rich embed.
func (d *Discord) Send(ctx context.Context, webhookURL string, e Event) error {
	embed := discordEmbed{
		Title:     e.Title(),
		Color:     colorGreen,
		Timestamp: e.At.UTC().Format(time.RFC3339),
	}
	switch {
	case e.Test:
		embed.Color = colorBlue
		embed.Description = e.Body()
	case e.Down:
		embed.Color = colorRed
		embed.URL = e.SiteURL
		embed.Description = e.SiteURL
		embed.Fields = []discordField{{Name: "Reason", Value: truncate(e.Reason, 1000)}}
	default:
		embed.URL = e.SiteURL
		embed.Description = e.SiteURL
		if e.Downtime > 0 {
			embed.Fields = []discordField{{Name: "Down for", Value: FormatDuration(e.Downtime), Inline: true}}
		}
	}

	body, err := json.Marshal(discordMessage{Embeds: []discordEmbed{embed}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.Client.Do(req)
	if err != nil {
		return fmt.Errorf("discord: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("discord: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
