package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/authz"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/features"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/siteingest"
)

// WhatsAppOptions wires WhatsApp alerts (ADR-022). Without a client and a
// store every WhatsApp route answers 503.
type WhatsAppOptions struct {
	Client  *siteingest.WhatsAppClient
	Targets siteingest.WhatsAppTargetStore
	// Number is the business number people send their link code to, digits
	// only (for wa.me links).
	Number      string
	AppSecret   string
	VerifyToken string
}

const whatsAppWebhookLimit = 1 << 20

func (s *Server) registerWhatsAppRoutes() {
	s.mux.HandleFunc("GET /v1/webhooks/whatsapp", s.verifyWhatsAppWebhook)
	s.mux.HandleFunc("POST /v1/webhooks/whatsapp", s.receiveWhatsAppWebhook)
	s.mux.Handle("GET /v1/notifications/whatsapp", s.authenticate(http.HandlerFunc(s.listWhatsAppTargets)))
	s.mux.Handle("POST /v1/notifications/whatsapp/link-codes", s.authenticate(http.HandlerFunc(s.createWhatsAppLinkCode)))
	s.mux.Handle("DELETE /v1/notifications/whatsapp/{id}", s.authenticate(http.HandlerFunc(s.deleteWhatsAppTarget)))
}

func (s *Server) whatsAppReady(w http.ResponseWriter) bool {
	if s.siteIngest.WhatsApp.Client == nil || s.siteIngest.WhatsApp.Targets == nil {
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "WhatsApp alerts are not configured.")
		return false
	}
	return true
}

// whatsAppPlan reports whether the workspace's plan includes WhatsApp alerts
// and whether the workspace has them switched on. Without a feature service
// (local development) everything is allowed.
func (s *Server) whatsAppPlan(ctx context.Context, tenantID string) (included, on bool, err error) {
	if s.siteIngest.Features == nil {
		return true, true, nil
	}
	effective, err := s.siteIngest.Features.Effective(ctx, tenantID)
	if err != nil {
		return false, false, err
	}
	item := effective[features.WhatsAppAlerts]
	return item.Included, item.On(), nil
}

// verifyWhatsAppWebhook answers Meta's one-time subscription check.
func (s *Server) verifyWhatsAppWebhook(w http.ResponseWriter, r *http.Request) {
	token := s.siteIngest.WhatsApp.VerifyToken
	query := r.URL.Query()
	if token == "" || query.Get("hub.mode") != "subscribe" ||
		subtle.ConstantTimeCompare([]byte(query.Get("hub.verify_token")), []byte(token)) != 1 {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "Verification failed.")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, query.Get("hub.challenge"))
}

// receiveWhatsAppWebhook handles messages people send to the business number:
// "LINK <code>" and STOP. Only deliveries signed with the app secret count.
func (s *Server) receiveWhatsAppWebhook(w http.ResponseWriter, r *http.Request) {
	options := s.siteIngest.WhatsApp
	if options.Client == nil || options.Targets == nil || options.AppSecret == "" {
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "WhatsApp alerts are not configured.")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, whatsAppWebhookLimit+1))
	if err != nil || len(body) > whatsAppWebhookLimit {
		writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "Payload too large.")
		return
	}
	if !siteingest.VerifyWhatsAppSignature(body, r.Header.Get("X-Hub-Signature-256"), options.AppSecret) {
		writeError(w, http.StatusUnauthorized, "AUTH_REQUIRED", "Invalid signature.")
		return
	}
	messages, err := siteingest.ParseWhatsAppWebhook(body, options.Client.PhoneNumberID)
	if err != nil {
		// Signed but unreadable: answer 200 so Meta does not retry it forever.
		w.WriteHeader(http.StatusOK)
		return
	}
	var sites func(context.Context, string, string) string
	if s.tenants != nil {
		sites = siteingest.SiteNamer(s.tenants)
	}
	for _, message := range messages {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		siteingest.HandleWhatsAppMessage(ctx, options.Client, options.Targets, sites, message, log.Printf)
		cancel()
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) listWhatsAppTargets(w http.ResponseWriter, r *http.Request) {
	principal, tenantID, ok := s.userTenant(w, r, authz.CapabilityConfigRead)
	if !ok || !s.whatsAppReady(w) {
		return
	}
	siteID, ok := siteFromQuery(w, r, principal, tenantID, false)
	if !ok {
		return
	}
	included, on, err := s.whatsAppPlan(r.Context(), tenantID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "WhatsApp alerts unavailable.")
		return
	}
	targets, err := s.siteIngest.WhatsApp.Targets.Targets(r.Context(), tenantID, siteID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "WhatsApp alerts unavailable.")
		return
	}
	visible := make([]siteingest.WhatsAppTarget, 0, len(targets))
	for _, target := range targets {
		if authz.CanAccessSite(principal, tenantID, target.SiteID) {
			visible = append(visible, target)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": visible, "meta": map[string]any{
		"count": len(visible), "number": s.siteIngest.WhatsApp.Number, "included": included, "on": on,
	}})
}

func (s *Server) createWhatsAppLinkCode(w http.ResponseWriter, r *http.Request) {
	principal, tenantID, ok := s.userTenant(w, r, authz.CapabilityConfigWrite)
	if !ok || !s.whatsAppReady(w) {
		return
	}
	var input telegramLinkRequest
	if !decodeBody(w, r, &input) {
		return
	}
	siteID := strings.TrimSpace(input.SiteID)
	if _, err := uuid.Parse(siteID); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "site_id must be a UUID.")
		return
	}
	if err := authz.Authorize(principal, authz.Request{Capability: authz.CapabilityConfigWrite, TenantID: tenantID, SiteID: siteID}); err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Resource not found.")
		return
	}
	included, _, err := s.whatsAppPlan(r.Context(), tenantID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "WhatsApp alerts unavailable.")
		return
	}
	if !included {
		writeError(w, http.StatusForbidden, "FEATURE_NOT_INCLUDED", "WhatsApp alerts are not in your plan. Ask your SyncCam contact to add them.")
		return
	}
	code, expiresAt, err := s.siteIngest.WhatsApp.Targets.CreateLinkCode(r.Context(), tenantID, siteID, principal.UserID)
	if errors.Is(err, siteingest.ErrSiteNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Resource not found.")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "WhatsApp alerts unavailable.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{
		"code": code, "expires_at": expiresAt, "number": s.siteIngest.WhatsApp.Number,
	}})
}

func (s *Server) deleteWhatsAppTarget(w http.ResponseWriter, r *http.Request) {
	principal, tenantID, ok := s.userTenant(w, r, authz.CapabilityConfigWrite)
	if !ok || !s.whatsAppReady(w) {
		return
	}
	targetID := r.PathValue("id")
	targets, err := s.siteIngest.WhatsApp.Targets.Targets(r.Context(), tenantID, "")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "WhatsApp alerts unavailable.")
		return
	}
	for _, target := range targets {
		if target.ID != targetID {
			continue
		}
		if authz.Authorize(principal, authz.Request{Capability: authz.CapabilityConfigWrite, TenantID: tenantID, SiteID: target.SiteID}) != nil {
			break
		}
		if err := s.siteIngest.WhatsApp.Targets.Delete(r.Context(), tenantID, targetID); err != nil {
			writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "WhatsApp alerts unavailable.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeError(w, http.StatusNotFound, "NOT_FOUND", "Resource not found.")
}
