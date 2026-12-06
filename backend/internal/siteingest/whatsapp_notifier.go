package siteingest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/syncaitechnologies/SyncamAi/backend/internal/alerting"
)

// DefaultWhatsAppCooldown is longer than Telegram's because every WhatsApp
// message costs money. Override it with SYNCAM_WHATSAPP_COOLDOWN_SECONDS.
const DefaultWhatsAppCooldown = 60 * time.Second

// WhatsAppNotifier sends each new alert to the WhatsApp numbers linked to the
// alert's site, as an approved template with the snapshot as its picture.
type WhatsAppNotifier struct {
	Client   *WhatsAppClient
	Targets  WhatsAppTargetStore
	Evidence EvidenceStore
	Describe DescribeFunc
	// Allowed reports whether the workspace's plan includes WhatsApp alerts
	// and the workspace has them switched on. It must fail closed.
	Allowed  func(ctx context.Context, tenantID string) bool
	Language string
	Cooldown time.Duration
	Now      func() time.Time
	Logf     func(string, ...any)

	gate cooldownGate
}

func (n *WhatsAppNotifier) logf(format string, args ...any) {
	if n.Logf != nil {
		n.Logf(format, args...)
	}
}

// AlertCreated implements alerting.Notifier.
func (n *WhatsAppNotifier) AlertCreated(parent context.Context, alert alerting.Alert, evidenceRefs []string) {
	if n == nil || n.Client == nil || n.Targets == nil || n.Allowed == nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	if !n.Allowed(ctx, alert.TenantID) {
		return
	}
	targets, err := n.Targets.Targets(ctx, alert.TenantID, alert.SiteID)
	if err != nil {
		n.logf("whatsapp targets unavailable: %v", err)
		return
	}
	recipients := make([]WhatsAppTarget, 0, len(targets))
	for _, target := range targets {
		if !target.Muted && severityRank[alert.Severity] >= severityRank[target.MinSeverity] {
			recipients = append(recipients, target)
		}
	}
	if len(recipients) == 0 {
		return
	}
	now := time.Now()
	if n.Now != nil {
		now = n.Now()
	}
	cooldown := n.Cooldown
	if cooldown == 0 {
		cooldown = DefaultWhatsAppCooldown
	}
	if !n.gate.allow(alert, now, cooldown) {
		return
	}
	labels := AlertLabels{}
	if n.Describe != nil {
		labels = n.Describe(ctx, alert)
	}
	params := WhatsAppParams(Title(alert.EventType), labels, alert.OccurredAt, alert.Severity)
	template, imageID := WhatsAppTextTemplate, ""
	if photo := alertSnapshot(ctx, n.Evidence, alert.TenantID, evidenceRefs, n.logf); photo != nil {
		if id, err := n.Client.UploadMedia(ctx, photo); err == nil {
			template, imageID = WhatsAppPhotoTemplate, id
		} else {
			n.logf("whatsapp snapshot upload failed, sending text: %v", err)
		}
	}
	language := n.Language
	if language == "" {
		language = "en"
	}
	for _, target := range recipients {
		if err := n.Client.SendTemplate(ctx, target.WaID, template, language, imageID, params); err != nil {
			n.logf("whatsapp delivery failed for target %s: %v", target.ID, err)
		}
	}
}

// MemoryWhatsAppStore is a deterministic WhatsAppTargetStore for tests.
type MemoryWhatsAppStore struct {
	mu      sync.Mutex
	targets []WhatsAppTarget
	codes   map[string]memoryLink
}

func NewMemoryWhatsAppStore(targets ...WhatsAppTarget) *MemoryWhatsAppStore {
	return &MemoryWhatsAppStore{targets: append([]WhatsAppTarget(nil), targets...), codes: map[string]memoryLink{}}
}

func (s *MemoryWhatsAppStore) Targets(_ context.Context, tenantID, siteID string) ([]WhatsAppTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]WhatsAppTarget, 0)
	for _, target := range s.targets {
		if target.TenantID == tenantID && (siteID == "" || target.SiteID == siteID) {
			target.Number = MaskWhatsAppNumber(target.WaID)
			result = append(result, target)
		}
	}
	return result, nil
}

func (s *MemoryWhatsAppStore) CreateLinkCode(_ context.Context, tenantID, siteID, _ string) (string, time.Time, error) {
	code, err := NewLinkCode()
	if err != nil {
		return "", time.Time{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expiresAt := time.Now().UTC().Add(LinkCodeTTL)
	s.codes[code] = memoryLink{tenantID: tenantID, siteID: siteID, expiresAt: expiresAt}
	return code, expiresAt, nil
}

func (s *MemoryWhatsAppStore) Redeem(_ context.Context, code, waID, profileName string) (string, string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	link, ok := s.codes[normalizeLinkCode(code)]
	if !ok || link.used || time.Now().After(link.expiresAt) || !validWaID(waID) {
		return "", "", false, nil
	}
	link.used = true
	s.codes[normalizeLinkCode(code)] = link
	s.targets = append(s.targets, WhatsAppTarget{ID: fmt.Sprintf("wa-%d", len(s.targets)+1), TenantID: link.tenantID, SiteID: link.siteID, WaID: waID, ProfileName: profileName, MinSeverity: "medium", CreatedAt: time.Now().UTC()})
	return link.tenantID, link.siteID, true, nil
}

func (s *MemoryWhatsAppStore) Unlink(_ context.Context, waID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.targets[:0]
	removed := 0
	for _, target := range s.targets {
		if target.WaID == waID {
			removed++
			continue
		}
		kept = append(kept, target)
	}
	s.targets = kept
	return removed, nil
}

func (s *MemoryWhatsAppStore) Delete(_ context.Context, tenantID, targetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for index, target := range s.targets {
		if target.ID == targetID && target.TenantID == tenantID {
			s.targets = append(s.targets[:index], s.targets[index+1:]...)
			return nil
		}
	}
	return ErrKeyNotFound
}
