package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/syncaitechnologies/SyncamAi/backend/internal/alerting"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/eventing"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/features"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/siteingest"
)

const (
	waSecret = "app-secret"
	waNumber = "919000000000"
)

type whatsAppFixture struct {
	*ingestFixture
	store    *siteingest.MemoryWhatsAppStore
	features *features.MemoryStore
	service  *features.Service
	replies  func() []string
}

func newWhatsAppFixture(t *testing.T, configured bool) *whatsAppFixture {
	t.Helper()
	var mu sync.Mutex
	replies := []string{}
	graph := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text struct {
				Body string `json:"body"`
			} `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		replies = append(replies, body.Text.Body)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"messages":[{"id":"wamid.1"}]}`))
	}))
	t.Cleanup(graph.Close)
	fixture := &whatsAppFixture{
		ingestFixture: &ingestFixture{keys: siteingest.NewMemoryKeyStore(), evidence: siteingest.NewMemoryEvidenceStore(), targets: siteingest.NewMemoryTargetStore()},
		store:         siteingest.NewMemoryWhatsAppStore(),
		features:      features.NewMemoryStore(),
		replies: func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), replies...)
		},
	}
	fixture.service = features.NewService(fixture.features)
	options := SiteIngestOptions{Keys: fixture.keys, Evidence: fixture.evidence, Features: fixture.service}
	if configured {
		options.WhatsApp = WhatsAppOptions{
			Client:  &siteingest.WhatsAppClient{Token: "tok", PhoneNumberID: "555", BaseURL: graph.URL},
			Targets: fixture.store, Number: waNumber, AppSecret: waSecret, VerifyToken: "verify-me",
		}
	}
	events := eventRepositoryFunc(func(context.Context, eventing.IngestCommand) (eventing.IngestResult, error) {
		return eventing.IngestResult{}, nil
	})
	fixture.handler = NewWithSiteIngest(fakeVerifier{principal: siteAdmin()}, ingestSites{}, events, &alerting.MemoryRepository{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, options)
	return fixture
}

func whatsAppDelivery(from, text string) []byte {
	payload, _ := json.Marshal(map[string]any{"entry": []any{map[string]any{"changes": []any{map[string]any{
		"field": "messages",
		"value": map[string]any{
			"metadata": map[string]any{"phone_number_id": "555"},
			"contacts": []any{map[string]any{"wa_id": from, "profile": map[string]any{"name": "Ann"}}},
			"messages": []any{map[string]any{"from": from, "type": "text", "text": map[string]any{"body": text}}},
		},
	}}}}})
	return payload
}

func signed(body []byte) map[string]string {
	mac := hmac.New(sha256.New, []byte(waSecret))
	mac.Write(body)
	return map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil))}
}

func TestWhatsAppWebhookVerifiesAndLinksOnlySignedMessages(t *testing.T) {
	fixture := newWhatsAppFixture(t, true)
	response := fixture.do(http.MethodGet, "/v1/webhooks/whatsapp?hub.mode=subscribe&hub.verify_token=verify-me&hub.challenge=12345", "", nil, "", nil)
	if response.Code != http.StatusOK || response.Body.String() != "12345" {
		t.Fatalf("verify handshake: %d %q", response.Code, response.Body.String())
	}
	response = fixture.do(http.MethodGet, "/v1/webhooks/whatsapp?hub.mode=subscribe&hub.verify_token=wrong&hub.challenge=12345", "", nil, "", nil)
	if response.Code != http.StatusForbidden {
		t.Fatalf("wrong verify token: %d", response.Code)
	}

	code, _, _ := fixture.store.CreateLinkCode(context.Background(), ingestTenant, ingestSite, "admin-1")
	body := whatsAppDelivery("919876543210", "LINK "+code)
	response = fixture.do(http.MethodPost, "/v1/webhooks/whatsapp", "", body, "application/json", map[string]string{"X-Hub-Signature-256": "sha256=00"})
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned delivery: %d", response.Code)
	}
	if listed, _ := fixture.store.Targets(context.Background(), ingestTenant, ""); len(listed) != 0 {
		t.Fatal("an unsigned delivery must not link")
	}
	response = fixture.do(http.MethodPost, "/v1/webhooks/whatsapp", "", body, "application/json", signed(body))
	if response.Code != http.StatusOK {
		t.Fatalf("signed delivery: %d", response.Code)
	}
	if listed, _ := fixture.store.Targets(context.Background(), ingestTenant, ingestSite); len(listed) != 1 {
		t.Fatalf("number not linked: %+v", listed)
	}
	if replies := fixture.replies(); len(replies) != 1 || !strings.Contains(replies[0], "Warehouse") {
		t.Fatalf("link reply: %q", replies)
	}
	junk := []byte("not json")
	if response = fixture.do(http.MethodPost, "/v1/webhooks/whatsapp", "", junk, "application/json", signed(junk)); response.Code != http.StatusOK {
		t.Fatalf("signed junk must be acknowledged: %d", response.Code)
	}
	huge := make([]byte, whatsAppWebhookLimit+1)
	if response = fixture.do(http.MethodPost, "/v1/webhooks/whatsapp", "", huge, "application/json", nil); response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized delivery: %d", response.Code)
	}
}

func TestWhatsAppLinkCodesNeedThePlanAndListMaskedNumbers(t *testing.T) {
	fixture := newWhatsAppFixture(t, true)
	headers := map[string]string{tenantHeader: ingestTenant}
	request := []byte(`{"site_id":"` + ingestSite + `"}`)
	response := fixture.do(http.MethodPost, "/v1/notifications/whatsapp/link-codes", "valid", request, "application/json", headers)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "FEATURE_NOT_INCLUDED") {
		t.Fatalf("not in plan: %d %s", response.Code, response.Body.String())
	}
	response = fixture.do(http.MethodGet, "/v1/notifications/whatsapp?site_id="+ingestSite, "valid", nil, "", headers)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"included":false`) {
		t.Fatalf("list before plan: %d %s", response.Code, response.Body.String())
	}

	fixture.features.Snapshots[ingestTenant] = features.Snapshot{Plan: "active", Included: map[features.Key]bool{features.WhatsAppAlerts: true}}
	fixture.service.Invalidate(ingestTenant)
	response = fixture.do(http.MethodPost, "/v1/notifications/whatsapp/link-codes", "valid", request, "application/json", headers)
	if response.Code != http.StatusCreated || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("link code: %d %s", response.Code, response.Body.String())
	}
	var link struct {
		Data struct {
			Code   string `json:"code"`
			Number string `json:"number"`
		} `json:"data"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &link)
	if len(link.Data.Code) != 8 || link.Data.Number != waNumber {
		t.Fatalf("unexpected link: %s", response.Body.String())
	}
	if _, _, ok, _ := fixture.store.Redeem(context.Background(), link.Data.Code, "919876543210", "Ann"); !ok {
		t.Fatal("code did not redeem")
	}
	response = fixture.do(http.MethodGet, "/v1/notifications/whatsapp?site_id="+ingestSite, "valid", nil, "", headers)
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "919876543210") || !strings.Contains(response.Body.String(), "+9198") {
		t.Fatalf("list must mask numbers: %s", response.Body.String())
	}
	var targets struct {
		Data []siteingest.WhatsAppTarget `json:"data"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &targets)
	if response = fixture.do(http.MethodDelete, "/v1/notifications/whatsapp/"+ingestZone, "valid", nil, "", headers); response.Code != http.StatusNotFound {
		t.Fatalf("unknown target: %d", response.Code)
	}
	if response = fixture.do(http.MethodDelete, "/v1/notifications/whatsapp/"+targets.Data[0].ID, "valid", nil, "", headers); response.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", response.Code)
	}

	for _, bad := range []struct {
		body []byte
		want int
	}{
		{[]byte(`{"site_id":"nope"}`), http.StatusUnprocessableEntity},
		{[]byte(`{"site_id":"` + ingestOtherSite + `"}`), http.StatusNotFound},
	} {
		if response = fixture.do(http.MethodPost, "/v1/notifications/whatsapp/link-codes", "valid", bad.body, "application/json", headers); response.Code != bad.want {
			t.Fatalf("%s: %d", bad.body, response.Code)
		}
	}
	fixture.features.FailLoad = errors.New("down")
	fixture.service.Invalidate(ingestTenant)
	if response = fixture.do(http.MethodPost, "/v1/notifications/whatsapp/link-codes", "valid", request, "application/json", headers); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("feature lookup failure: %d", response.Code)
	}
}

func TestWhatsAppRoutesAnswer503WhenNotConfigured(t *testing.T) {
	fixture := newWhatsAppFixture(t, false)
	headers := map[string]string{tenantHeader: ingestTenant}
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/v1/notifications/whatsapp?site_id=" + ingestSite},
		{http.MethodPost, "/v1/notifications/whatsapp/link-codes"},
		{http.MethodDelete, "/v1/notifications/whatsapp/" + ingestZone},
		{http.MethodPost, "/v1/webhooks/whatsapp"},
	} {
		response := fixture.do(call.method, call.path, "valid", []byte(`{"site_id":"`+ingestSite+`"}`), "application/json", headers)
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: %d", call.method, call.path, response.Code)
		}
	}
	if response := fixture.do(http.MethodGet, "/v1/webhooks/whatsapp?hub.mode=subscribe&hub.verify_token=&hub.challenge=1", "", nil, "", nil); response.Code != http.StatusForbidden {
		t.Fatalf("verify without a token must fail: %d", response.Code)
	}
}
