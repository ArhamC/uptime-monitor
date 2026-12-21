package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/ArhamC/uptime-monitor/internal/alert"
)

// settingsResponse is what the settings page shows.
type settingsResponse struct {
	DiscordWebhook string `json:"discord_webhook"`
	AlertEmail     string `json:"alert_email"`
	EmailAvailable bool   `json:"email_available"` // false when the server has no SMTP setup
}

type settingsRequest struct {
	DiscordWebhook string `json:"discord_webhook"`
	AlertEmail     string `json:"alert_email"`
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())
	writeJSON(w, http.StatusOK, settingsResponse{
		DiscordWebhook: user.DiscordWebhook,
		AlertEmail:     user.AlertEmail,
		EmailAvailable: s.alerts.EmailEnabled(),
	})
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r.Context())
	var req settingsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.DiscordWebhook = strings.TrimSpace(req.DiscordWebhook)
	req.AlertEmail = strings.TrimSpace(req.AlertEmail)

	if req.DiscordWebhook != "" && !alert.ValidDiscordWebhook(req.DiscordWebhook) {
		writeError(w, http.StatusBadRequest, "that isn't a Discord webhook URL (it should start with https://discord.com/api/webhooks/)")
		return
	}
	if req.AlertEmail != "" {
		if !s.alerts.EmailEnabled() {
			writeError(w, http.StatusBadRequest, "email alerts aren't set up on this server")
			return
		}
		email, ok := normalizeEmail(req.AlertEmail)
		if !ok {
			writeError(w, http.StatusBadRequest, "enter a valid email address")
			return
		}
		req.AlertEmail = email
	}

	if err := s.store.UpdateAlertSettings(r.Context(), user.ID, req.DiscordWebhook, req.AlertEmail); err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settingsResponse{
		DiscordWebhook: req.DiscordWebhook,
		AlertEmail:     req.AlertEmail,
		EmailAvailable: s.alerts.EmailEnabled(),
	})
}

func (s *Server) testAlert(w http.ResponseWriter, r *http.Request) {
	err := s.alerts.SendTest(r.Context(), currentUser(r.Context()))
	switch {
	case errors.Is(err, alert.ErrNoChannels):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		// The message comes from Discord or the mail server and helps the
		// user fix their setup (e.g. "Unknown Webhook").
		s.logger.Warn("test alert failed", "err", err)
		writeError(w, http.StatusBadGateway, "sending failed: "+err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
	}
}
