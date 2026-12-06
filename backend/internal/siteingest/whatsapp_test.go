package siteingest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pashagolub/pgxmock/v5"
	"github.com/syncaitechnologies/SyncamAi/backend/internal/alerting"
)

type graphCall struct {
	path    string
	auth    string
	upload  []byte
	payload map[string]any
}

// fakeGraph records WhatsApp Cloud API calls. failMedia makes uploads fail.
func fakeGraph(t *testing.T, failMedia bool) (*httptest.Server, func() []graphCall) {
	t.Helper()
	var mu sync.Mutex
	calls := []graphCall{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := graphCall{path: r.URL.Path, auth: r.Header.Get("Authorization")}
		if strings.HasSuffix(r.URL.Path, "/media") {
			if failMedia {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"bad media","code":131053}}`))
				return
			}
			file, _, err := r.FormFile("file")
			if err == nil {
				call.upload, _ = io.ReadAll(file)
			}
			mu.Lock()
			calls = append(calls, call)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"media-1"}`))
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&call.payload)
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"messages":[{"id":"wamid.1"}]}`))
	}))
	t.Cleanup(server.Close)
	return server, func() []graphCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]graphCall(nil), calls...)
	}
}

func templateName(call graphCall) string {
	template, _ := call.payload["template"].(map[string]any)
	name, _ := template["name"].(string)
	return name
}

func TestWhatsAppNotifierSendsPhotoTemplateRespectsSeverityCooldownAndPlan(t *testing.T) {
	server, calls := fakeGraph(t, false)
	evidence := NewMemoryEvidenceStore()
	ref, _ := evidence.Put(context.Background(), testTenant, testSite, jpegBytes)
	targets := NewMemoryWhatsAppStore(
		WhatsAppTarget{ID: "a", TenantID: testTenant, SiteID: testSite, WaID: "919876543210", MinSeverity: "medium"},
		WhatsAppTarget{ID: "b", TenantID: testTenant, SiteID: testSite, WaID: "919876543211", MinSeverity: "critical"},
		WhatsAppTarget{ID: "c", TenantID: testTenant, SiteID: testSite, WaID: "919876543212", MinSeverity: "low", Muted: true},
	)
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	allowed := false
	notifier := &WhatsAppNotifier{
		Client:   &WhatsAppClient{Token: "tok", PhoneNumberID: "555", BaseURL: server.URL},
		Targets:  targets,
		Evidence: evidence,
		Describe: func(context.Context, alerting.Alert) AlertLabels {
			return AlertLabels{ZoneName: "Yard\nNorth", SiteName: "Warehouse", CameraName: "Gate"}
		},
		Allowed: func(context.Context, string) bool { return allowed },
		Now:     func() time.Time { return now },
	}
	alert := alerting.Alert{TenantID: testTenant, SiteID: testSite, ZoneID: "z", EventType: "intrusion", Severity: "high", OccurredAt: now}

	notifier.AlertCreated(context.Background(), alert, []string{ref})
	if got := calls(); len(got) != 0 {
		t.Fatalf("not in plan must send nothing: %+v", got)
	}

	allowed = true
	notifier.AlertCreated(context.Background(), alert, []string{ref})
	got := calls()
	if len(got) != 2 || got[0].path != "/555/media" || string(got[0].upload) != string(jpegBytes) || got[0].auth != "Bearer tok" {
		t.Fatalf("expected an upload then one send: %+v", got)
	}
	if got[1].path != "/555/messages" || got[1].payload["to"] != "919876543210" || templateName(got[1]) != WhatsAppPhotoTemplate {
		t.Fatalf("unexpected send: %+v", got[1].payload)
	}
	encoded, _ := json.Marshal(got[1].payload)
	if !strings.Contains(string(encoded), `"media-1"`) || !strings.Contains(string(encoded), `"Yard North"`) || !strings.Contains(string(encoded), `"HIGH"`) {
		t.Fatalf("template must carry the photo and clean params: %s", encoded)
	}

	notifier.AlertCreated(context.Background(), alert, []string{ref})
	if len(calls()) != 2 {
		t.Fatal("cooldown must suppress a repeat")
	}
	now = now.Add(DefaultWhatsAppCooldown + time.Second)
	notifier.AlertCreated(context.Background(), alert, nil)
	got = calls()
	if len(got) != 3 || templateName(got[2]) != WhatsAppTextTemplate {
		t.Fatalf("no snapshot must send the text template: %+v", got)
	}
}

func TestWhatsAppNotifierFallsBackToTextWhenUploadFails(t *testing.T) {
	server, calls := fakeGraph(t, true)
	evidence := NewMemoryEvidenceStore()
	ref, _ := evidence.Put(context.Background(), testTenant, testSite, jpegBytes)
	logs := []string{}
	notifier := &WhatsAppNotifier{
		Client:   &WhatsAppClient{Token: "tok", PhoneNumberID: "555", BaseURL: server.URL},
		Targets:  NewMemoryWhatsAppStore(WhatsAppTarget{ID: "a", TenantID: testTenant, SiteID: testSite, WaID: "919876543210", MinSeverity: "low"}),
		Evidence: evidence,
		Allowed:  func(context.Context, string) bool { return true },
		Language: "en_US",
		Logf:     func(format string, args ...any) { logs = append(logs, format) },
	}
	notifier.AlertCreated(context.Background(), alerting.Alert{TenantID: testTenant, SiteID: testSite, EventType: "loitering", Severity: "low"}, []string{ref})
	got := calls()
	if len(got) != 1 || templateName(got[0]) != WhatsAppTextTemplate || len(logs) == 0 {
		t.Fatalf("upload failure must fall back to text: %+v %q", got, logs)
	}
	template := got[0].payload["template"].(map[string]any)
	if template["language"].(map[string]any)["code"] != "en_US" {
		t.Fatalf("language not passed: %+v", template)
	}

	var nilNotifier *WhatsAppNotifier
	nilNotifier.AlertCreated(context.Background(), alerting.Alert{}, nil)
	(&WhatsAppNotifier{Client: notifier.Client, Targets: notifier.Targets}).AlertCreated(context.Background(), alerting.Alert{TenantID: testTenant, SiteID: testSite, Severity: "critical"}, nil)
	if len(calls()) != 1 {
		t.Fatal("without an Allowed check nothing may be sent")
	}
}

func TestWhatsAppClientNeverLeaksTokenInErrors(t *testing.T) {
	client := &WhatsAppClient{Token: "EAAG-SECRET", PhoneNumberID: "555", BaseURL: "http://127.0.0.1:1"}
	if err := client.SendText(context.Background(), "919876543210", "x"); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("token leaked or no error: %v", err)
	}
	if _, err := client.UploadMedia(context.Background(), jpegBytes); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("token leaked or no error: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/media") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		if r.URL.Query().Get("plain") == "" {
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid OAuth access token","code":190}}`))
		}
	}))
	defer server.Close()
	client.BaseURL = server.URL
	if err := client.SendTemplate(context.Background(), "919876543210", "syncam_alert", "en", "", []string{"a"}); err == nil || !strings.Contains(err.Error(), "code 190") {
		t.Fatalf("rejection must surface: %v", err)
	}
	if _, err := client.UploadMedia(context.Background(), jpegBytes); err == nil || !strings.Contains(err.Error(), "no id") {
		t.Fatalf("empty upload answer must fail: %v", err)
	}
	client.BaseURL = server.URL + "/?plain=1#"
	if err := client.SendText(context.Background(), "919876543210", "x"); err == nil {
		t.Fatal("non-JSON rejection must fail")
	}
}

func TestWhatsAppTemplateParamsAndMasking(t *testing.T) {
	if templateParam("  a\n\tb   c ") != "a b c" || templateParam(" ") != "-" {
		t.Fatal("params must be single-line and non-empty")
	}
	if long := templateParam(strings.Repeat("é", 200)); len([]rune(long)) != 120 || !strings.HasSuffix(long, "…") {
		t.Fatalf("long params must be cut: %d", len([]rune(long)))
	}
	params := WhatsAppParams("Intrusion", AlertLabels{ZoneName: "Yard", SiteName: "Site", CameraName: "Cam"}, time.Date(2026, 12, 6, 4, 30, 0, 0, time.UTC), "high")
	if len(params) != 6 || params[0] != "Intrusion" || params[5] != "HIGH" || params[4] == "" {
		t.Fatalf("unexpected params %q", params)
	}
	if MaskWhatsAppNumber("919876543210") != "+9198•••••210" || MaskWhatsAppNumber("1234567") != "+•••••••" {
		t.Fatalf("masking: %q %q", MaskWhatsAppNumber("919876543210"), MaskWhatsAppNumber("1234567"))
	}
}

func signWhatsApp(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWhatsAppSignatureAndWebhookParsing(t *testing.T) {
	body := []byte(`{"entry":[{"changes":[
		{"field":"messages","value":{"metadata":{"phone_number_id":"555"},
			"contacts":[{"wa_id":"919876543210","profile":{"name":"Ann"}}],
			"messages":[{"from":"919876543210","type":"text","text":{"body":"LINK abcd2345"}},
				{"from":"919876543210","type":"image"},
				{"from":"not-a-number","type":"text","text":{"body":"x"}}]}},
		{"field":"messages","value":{"metadata":{"phone_number_id":"999"},"messages":[{"from":"919876543211","type":"text","text":{"body":"STOP"}}]}},
		{"field":"statuses","value":{"metadata":{"phone_number_id":"555"}}}]}]}`)
	if !VerifyWhatsAppSignature(body, signWhatsApp(body, "app-secret"), "app-secret") {
		t.Fatal("valid signature rejected")
	}
	for _, header := range []string{"", "sha1=abc", "sha256=zz", signWhatsApp(body, "other")} {
		if VerifyWhatsAppSignature(body, header, "app-secret") {
			t.Fatalf("bad signature %q accepted", header)
		}
	}
	if VerifyWhatsAppSignature(body, signWhatsApp(body, ""), "") {
		t.Fatal("an empty secret must never verify")
	}
	messages, err := ParseWhatsAppWebhook(body, "555")
	if err != nil || len(messages) != 1 || messages[0].Name != "Ann" || messages[0].Text != "LINK abcd2345" {
		t.Fatalf("unexpected messages %+v %v", messages, err)
	}
	if _, err := ParseWhatsAppWebhook([]byte("{"), "555"); err == nil {
		t.Fatal("junk must fail")
	}
}

func TestHandleWhatsAppMessageLinksStopsAndHelps(t *testing.T) {
	server, calls := fakeGraph(t, false)
	client := &WhatsAppClient{Token: "tok", PhoneNumberID: "555", BaseURL: server.URL}
	store := NewMemoryWhatsAppStore()
	code, _, _ := store.CreateLinkCode(context.Background(), testTenant, testSite, "admin")
	sites := func(context.Context, string, string) string { return "Warehouse" }
	handle := func(text string) string {
		HandleWhatsAppMessage(context.Background(), client, store, sites, WhatsAppIncoming{From: "919876543210", Name: "Ann", Text: text}, t.Logf)
		got := calls()
		reply := got[len(got)-1].payload["text"].(map[string]any)["body"].(string)
		return reply
	}
	if reply := handle("hello"); !strings.Contains(reply, "Configuration → WhatsApp alerts") {
		t.Fatalf("help reply: %q", reply)
	}
	if reply := handle("LINK BADCODE1"); !strings.Contains(reply, "invalid or expired") {
		t.Fatalf("bad code reply: %q", reply)
	}
	if reply := handle("link " + strings.ToLower(code)); !strings.HasPrefix(reply, "✅ Linked") || !strings.Contains(reply, "Warehouse") {
		t.Fatalf("link reply: %q", reply)
	}
	listed, _ := store.Targets(context.Background(), testTenant, testSite)
	if len(listed) != 1 || listed[0].ProfileName != "Ann" || listed[0].Number != "+9198•••••210" {
		t.Fatalf("link not stored: %+v", listed)
	}
	if reply := handle(" stop "); !strings.HasPrefix(reply, "Done.") {
		t.Fatalf("stop reply: %q", reply)
	}
	if reply := handle("STOP"); !strings.Contains(reply, "doesn't get") {
		t.Fatalf("second stop reply: %q", reply)
	}
	failing := &failingWhatsAppStore{}
	HandleWhatsAppMessage(context.Background(), client, failing, nil, WhatsAppIncoming{From: "919876543210", Text: "STOP"}, t.Logf)
	HandleWhatsAppMessage(context.Background(), client, failing, nil, WhatsAppIncoming{From: "919876543210", Text: "LINK ABCD2345"}, t.Logf)
	got := calls()
	if !strings.Contains(got[len(got)-2].payload["text"].(map[string]any)["body"].(string), "send STOP again") ||
		!strings.Contains(got[len(got)-1].payload["text"].(map[string]any)["body"].(string), "try again") {
		t.Fatal("storage failures must ask the person to retry")
	}
}

type failingWhatsAppStore struct{ MemoryWhatsAppStore }

func (*failingWhatsAppStore) Redeem(context.Context, string, string, string) (string, string, bool, error) {
	return "", "", false, errors.New("down")
}

func (*failingWhatsAppStore) Unlink(context.Context, string) (int, error) {
	return 0, errors.New("down")
}

func TestMemoryWhatsAppStoreDelete(t *testing.T) {
	store := NewMemoryWhatsAppStore(WhatsAppTarget{ID: "a", TenantID: testTenant, SiteID: testSite, WaID: "919876543210"})
	if err := store.Delete(context.Background(), "other", "a"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatal("other tenant must not delete")
	}
	if err := store.Delete(context.Background(), testTenant, "a"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := store.Redeem(context.Background(), "NOPE1234", "919876543210", ""); ok {
		t.Fatal("unknown code redeemed")
	}
}

func TestPostgresWhatsAppStore(t *testing.T) {
	mock := newMock(t)
	store := NewPostgresWhatsAppStore(mock)
	ctx := context.Background()

	expectTenantTx(mock, pgx.ReadWrite)
	mock.ExpectQuery("SELECT EXISTS").WithArgs(testTenant, testSite).WillReturnRows(pgxmock.NewRows([]string{"exists"}).AddRow(true))
	mock.ExpectExec("INSERT INTO notify.whatsapp_link_codes").WithArgs(pgxmock.AnyArg(), testTenant, testSite, "admin", pgxmock.AnyArg()).WillReturnResult(pgxmock.NewResult("INSERT", 1))
	mock.ExpectCommit()
	if code, _, err := store.CreateLinkCode(ctx, testTenant, testSite, "admin"); err != nil || len(code) != 8 {
		t.Fatalf("link code: %v %q", err, code)
	}
	expectTenantTx(mock, pgx.ReadWrite)
	mock.ExpectQuery("SELECT EXISTS").WithArgs(testTenant, testSite).WillReturnRows(pgxmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectRollback()
	if _, _, err := store.CreateLinkCode(ctx, testTenant, testSite, "admin"); !errors.Is(err, ErrSiteNotFound) {
		t.Fatalf("missing site: %v", err)
	}

	if _, _, ok, err := store.Redeem(ctx, "ABCDEFGH", "12ab", "x"); ok || err != nil {
		t.Fatal("malformed number must not query")
	}
	mock.ExpectBeginTx(pgx.TxOptions{AccessMode: pgx.ReadWrite})
	mock.ExpectQuery("redeem_whatsapp_link").WithArgs(HashKey("ABCDEFGH"), "919876543210", "Ann").WillReturnRows(pgxmock.NewRows([]string{"tenant_id", "site_id"}).AddRow(testTenant, testSite))
	mock.ExpectCommit()
	if tenantID, siteID, ok, err := store.Redeem(ctx, " abcdefgh ", "919876543210", "Ann"); err != nil || !ok || tenantID != testTenant || siteID != testSite {
		t.Fatalf("redeem: %v %v", ok, err)
	}
	mock.ExpectBeginTx(pgx.TxOptions{AccessMode: pgx.ReadWrite})
	mock.ExpectQuery("redeem_whatsapp_link").WithArgs(HashKey("ABCDEFGH"), "919876543210", "Ann").WillReturnRows(pgxmock.NewRows([]string{"tenant_id", "site_id"}))
	mock.ExpectRollback()
	if _, _, ok, err := store.Redeem(ctx, "ABCDEFGH", "919876543210", "Ann"); ok || err != nil {
		t.Fatalf("used code: %v %v", ok, err)
	}

	if removed, err := store.Unlink(ctx, "bad"); removed != 0 || err != nil {
		t.Fatal("malformed number must not query")
	}
	mock.ExpectBeginTx(pgx.TxOptions{AccessMode: pgx.ReadWrite})
	mock.ExpectQuery("unlink_whatsapp").WithArgs("919876543210").WillReturnRows(pgxmock.NewRows([]string{"unlink_whatsapp"}).AddRow(2))
	mock.ExpectCommit()
	if removed, err := store.Unlink(ctx, "919876543210"); removed != 2 || err != nil {
		t.Fatalf("unlink: %d %v", removed, err)
	}

	expectTenantTx(mock, pgx.ReadOnly)
	mock.ExpectQuery("FROM notify.whatsapp_targets").WithArgs(testSite).WillReturnRows(pgxmock.NewRows([]string{"id", "tenant_id", "site_id", "wa_id", "profile_name", "min_severity", "muted", "created_at"}).
		AddRow(testKeyID, testTenant, testSite, "919876543210", "Ann", "medium", false, time.Now()))
	mock.ExpectCommit()
	targets, err := store.Targets(ctx, testTenant, testSite)
	if err != nil || len(targets) != 1 || targets[0].WaID != "919876543210" || targets[0].Number != "+9198•••••210" {
		t.Fatalf("targets: %v %+v", err, targets)
	}
	encoded, _ := json.Marshal(targets[0])
	if strings.Contains(string(encoded), "919876543210") {
		t.Fatalf("full number must never be serialised: %s", encoded)
	}

	expectTenantTx(mock, pgx.ReadWrite)
	mock.ExpectExec("DELETE FROM notify.whatsapp_targets").WithArgs(testKeyID).WillReturnResult(pgxmock.NewResult("DELETE", 1))
	mock.ExpectCommit()
	if err := store.Delete(ctx, testTenant, testKeyID); err != nil {
		t.Fatal(err)
	}
	expectTenantTx(mock, pgx.ReadWrite)
	mock.ExpectExec("DELETE FROM notify.whatsapp_targets").WithArgs(testKeyID).WillReturnResult(pgxmock.NewResult("DELETE", 0))
	mock.ExpectRollback()
	if err := store.Delete(ctx, testTenant, testKeyID); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("missing delete: %v", err)
	}
}
