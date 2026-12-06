package siteingest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// WhatsAppAPI is the Meta Graph API base, pinned to one version.
const WhatsAppAPI = "https://graph.facebook.com/v23.0"

// Message templates the platform owner registers once in WhatsApp Manager
// (docs/development/whatsapp-alerts.md). Alerts are business-initiated, so
// WhatsApp only delivers them as pre-approved templates.
const (
	WhatsAppPhotoTemplate = "syncam_alert_photo"
	WhatsAppTextTemplate  = "syncam_alert"
)

// WhatsAppClient is a minimal WhatsApp Cloud API client. The access token is
// a server secret and is never logged or returned to browsers.
type WhatsAppClient struct {
	Token         string
	PhoneNumberID string
	BaseURL       string
	Client        *http.Client
}

type whatsAppError struct {
	Error *struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
	} `json:"error"`
}

func (c *WhatsAppClient) endpoint(path string) string {
	base := c.BaseURL
	if base == "" {
		base = WhatsAppAPI
	}
	return strings.TrimRight(base, "/") + "/" + c.PhoneNumberID + "/" + path
}

func (c *WhatsAppClient) do(request *http.Request, timeout time.Duration) (json.RawMessage, error) {
	request.Header.Set("Authorization", "Bearer "+c.Token)
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	response, err := client.Do(request)
	if err != nil {
		// Never wrap the transport error: keep request details out of logs.
		return nil, errors.New("whatsapp request failed")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, errors.New("whatsapp response unreadable")
	}
	if response.StatusCode/100 != 2 {
		var decoded whatsAppError
		if json.Unmarshal(body, &decoded) == nil && decoded.Error != nil {
			return nil, fmt.Errorf("whatsapp rejected request: %s (code %d)", decoded.Error.Message, decoded.Error.Code)
		}
		return nil, fmt.Errorf("whatsapp rejected request (HTTP %d)", response.StatusCode)
	}
	return body, nil
}

func (c *WhatsAppClient) postJSON(ctx context.Context, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("messages"), bytes.NewReader(body))
	if err != nil {
		return errors.New("build whatsapp request failed")
	}
	request.Header.Set("Content-Type", "application/json")
	_, err = c.do(request, 15*time.Second)
	return err
}

// UploadMedia stores a JPEG with WhatsApp and returns its media id, which a
// template header can then show. WhatsApp keeps uploaded media for 30 days.
func (c *WhatsAppClient) UploadMedia(ctx context.Context, jpeg []byte) (string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("messaging_product", "whatsapp")
	_ = writer.WriteField("type", "image/jpeg")
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="snapshot.jpg"`)
	header.Set("Content-Type", "image/jpeg")
	part, err := writer.CreatePart(header)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(jpeg); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("media"), &body)
	if err != nil {
		return "", errors.New("build whatsapp request failed")
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	result, err := c.do(request, 30*time.Second)
	if err != nil {
		return "", err
	}
	var decoded struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(result, &decoded) != nil || decoded.ID == "" {
		return "", errors.New("whatsapp media upload returned no id")
	}
	return decoded.ID, nil
}

// SendTemplate sends an approved template. imageID, when set, fills an image
// header; params fill the body's {{1}}, {{2}}, ... in order.
func (c *WhatsAppClient) SendTemplate(ctx context.Context, to, name, language, imageID string, params []string) error {
	components := make([]map[string]any, 0, 2)
	if imageID != "" {
		components = append(components, map[string]any{
			"type":       "header",
			"parameters": []map[string]any{{"type": "image", "image": map[string]string{"id": imageID}}},
		})
	}
	body := make([]map[string]string, 0, len(params))
	for _, param := range params {
		body = append(body, map[string]string{"type": "text", "text": templateParam(param)})
	}
	components = append(components, map[string]any{"type": "body", "parameters": body})
	return c.postJSON(ctx, map[string]any{
		"messaging_product": "whatsapp",
		"to":                to,
		"type":              "template",
		"template": map[string]any{
			"name":       name,
			"language":   map[string]string{"code": language},
			"components": components,
		},
	})
}

// SendText sends a free-form reply. WhatsApp allows these only within 24
// hours of the person's last message, so it is used only to answer them.
func (c *WhatsAppClient) SendText(ctx context.Context, to, text string) error {
	return c.postJSON(ctx, map[string]any{
		"messaging_product": "whatsapp",
		"to":                to,
		"type":              "text",
		"text":              map[string]any{"body": text, "preview_url": false},
	})
}

var templateSpaces = regexp.MustCompile(`\s+`)

// templateParam makes a value WhatsApp accepts as a template parameter: no
// new lines or tabs, no runs of spaces, not empty, and not too long.
func templateParam(value string) string {
	value = strings.TrimSpace(templateSpaces.ReplaceAllString(value, " "))
	if value == "" {
		return "-"
	}
	if runes := []rune(value); len(runes) > 120 {
		value = string(runes[:119]) + "…"
	}
	return value
}

// WhatsAppParams are the body parameters both alert templates share:
// title, zone, site, camera, local time and severity.
func WhatsAppParams(alertTitle string, labels AlertLabels, occurred time.Time, severity string) []string {
	return []string{alertTitle, labels.ZoneName, labels.SiteName, labels.CameraName, localTime(occurred, labels.Timezone), strings.ToUpper(severity)}
}

// VerifyWhatsAppSignature checks Meta's X-Hub-Signature-256 header, an
// HMAC-SHA256 of the raw request body keyed with the app secret.
func VerifyWhatsAppSignature(body []byte, header, appSecret string) bool {
	if appSecret == "" || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(appSecret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// WhatsAppIncoming is one text message someone sent to the business number.
type WhatsAppIncoming struct {
	From string
	Name string
	Text string
}

// ParseWhatsAppWebhook returns the text messages in a webhook delivery that
// were sent to phoneNumberID. Statuses and other message types are ignored.
func ParseWhatsAppWebhook(body []byte, phoneNumberID string) ([]WhatsAppIncoming, error) {
	var payload struct {
		Entry []struct {
			Changes []struct {
				Field string `json:"field"`
				Value struct {
					Metadata struct {
						PhoneNumberID string `json:"phone_number_id"`
					} `json:"metadata"`
					Contacts []struct {
						WaID    string `json:"wa_id"`
						Profile struct {
							Name string `json:"name"`
						} `json:"profile"`
					} `json:"contacts"`
					Messages []struct {
						From string `json:"from"`
						Type string `json:"type"`
						Text struct {
							Body string `json:"body"`
						} `json:"text"`
					} `json:"messages"`
				} `json:"value"`
			} `json:"changes"`
		} `json:"entry"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("whatsapp webhook payload invalid")
	}
	messages := make([]WhatsAppIncoming, 0)
	for _, entry := range payload.Entry {
		for _, change := range entry.Changes {
			value := change.Value
			if change.Field != "messages" || value.Metadata.PhoneNumberID != phoneNumberID {
				continue
			}
			names := map[string]string{}
			for _, contact := range value.Contacts {
				names[contact.WaID] = contact.Profile.Name
			}
			for _, message := range value.Messages {
				if message.Type != "text" || !validWaID(message.From) {
					continue
				}
				messages = append(messages, WhatsAppIncoming{From: message.From, Name: names[message.From], Text: message.Text.Body})
			}
		}
	}
	return messages, nil
}

var waIDPattern = regexp.MustCompile(`^[0-9]{6,20}$`)

func validWaID(value string) bool { return waIDPattern.MatchString(value) }

// MaskWhatsAppNumber shows enough of a number to recognise it, for example
// +9198•••••210, so the dashboard never shows anyone's full number.
func MaskWhatsAppNumber(waID string) string {
	if len(waID) <= 7 {
		return "+" + strings.Repeat("•", len(waID))
	}
	return "+" + waID[:4] + strings.Repeat("•", len(waID)-7) + waID[len(waID)-3:]
}

// HandleWhatsAppMessage answers one incoming message: "LINK <code>" links the
// number to a site, STOP removes it everywhere, anything else gets help.
func HandleWhatsAppMessage(ctx context.Context, client *WhatsAppClient, store WhatsAppTargetStore, sites func(context.Context, string, string) string, message WhatsAppIncoming, logf func(string, ...any)) {
	reply := func(text string) {
		if err := client.SendText(ctx, message.From, text); err != nil {
			logf("whatsapp reply failed: %v", err)
		}
	}
	fields := strings.Fields(strings.ToUpper(message.Text))
	switch {
	case len(fields) == 1 && (fields[0] == "STOP" || fields[0] == "UNSUBSCRIBE"):
		removed, err := store.Unlink(ctx, message.From)
		if err != nil {
			logf("whatsapp unlink failed: %v", err)
			reply("Stopping failed because of a temporary problem. Please send STOP again in a minute.")
			return
		}
		if removed == 0 {
			reply("This number doesn't get SyncCam alerts.")
			return
		}
		reply("Done. This number won't get SyncCam alerts any more. To start again, link it from your SyncCam dashboard.")
	case len(fields) == 2 && fields[0] == "LINK":
		tenantID, siteID, ok, err := store.Redeem(ctx, fields[1], message.From, message.Name)
		if err != nil {
			logf("whatsapp link redemption failed: %v", err)
			reply("Linking failed because of a temporary problem. Please try again in a minute.")
			return
		}
		if !ok {
			reply("That code is invalid or expired. Create a new code in the SyncCam dashboard.")
			return
		}
		name := "your site"
		if sites != nil {
			if label := sites(ctx, tenantID, siteID); label != "" {
				name = label
			}
		}
		reply("✅ Linked. This number will now get SyncCam alerts with photos for " + name + ". Send STOP at any time to stop them.")
	default:
		reply("To get SyncCam alerts here, open Configuration → WhatsApp alerts in your SyncCam dashboard and send the code shown there. Send STOP to stop alerts.")
	}
}

// WhatsAppTarget is one WhatsApp number that receives a site's alerts. The
// full number never leaves the server; browsers see Number, which is masked.
type WhatsAppTarget struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	SiteID      string    `json:"site_id"`
	WaID        string    `json:"-"`
	Number      string    `json:"number"`
	ProfileName string    `json:"profile_name"`
	MinSeverity string    `json:"min_severity"`
	Muted       bool      `json:"muted"`
	CreatedAt   time.Time `json:"created_at"`
}

// WhatsAppTargetStore keeps linked numbers and their one-time link codes.
type WhatsAppTargetStore interface {
	Targets(ctx context.Context, tenantID, siteID string) ([]WhatsAppTarget, error)
	CreateLinkCode(ctx context.Context, tenantID, siteID, actorID string) (string, time.Time, error)
	Redeem(ctx context.Context, code, waID, profileName string) (tenantID, siteID string, ok bool, err error)
	// Unlink removes a number from every site of every workspace (STOP).
	Unlink(ctx context.Context, waID string) (int, error)
	Delete(ctx context.Context, tenantID, targetID string) error
}

type PostgresWhatsAppStore struct{ pool transactionPool }

func NewPostgresWhatsAppStore(pool transactionPool) *PostgresWhatsAppStore {
	return &PostgresWhatsAppStore{pool: pool}
}

func (s *PostgresWhatsAppStore) Targets(ctx context.Context, tenantID, siteID string) ([]WhatsAppTarget, error) {
	tx, err := beginTenantTx(ctx, s.pool, tenantID, pgx.ReadOnly)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		SELECT id::text, tenant_id::text, site_id::text, wa_id, profile_name, min_severity, muted, created_at
		FROM notify.whatsapp_targets
		WHERE ($1::uuid IS NULL OR site_id = $1::uuid)
		ORDER BY created_at
		LIMIT 50`, nullableUUID(siteID))
	if err != nil {
		return nil, fmt.Errorf("list whatsapp targets: %w", err)
	}
	defer rows.Close()
	targets := make([]WhatsAppTarget, 0)
	for rows.Next() {
		var target WhatsAppTarget
		if err := rows.Scan(&target.ID, &target.TenantID, &target.SiteID, &target.WaID, &target.ProfileName, &target.MinSeverity, &target.Muted, &target.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan whatsapp target: %w", err)
		}
		target.Number = MaskWhatsAppNumber(target.WaID)
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate whatsapp targets: %w", err)
	}
	return targets, tx.Commit(ctx)
}

func (s *PostgresWhatsAppStore) CreateLinkCode(ctx context.Context, tenantID, siteID, actorID string) (string, time.Time, error) {
	code, err := NewLinkCode()
	if err != nil {
		return "", time.Time{}, err
	}
	expiresAt := time.Now().UTC().Add(LinkCodeTTL)
	tx, err := beginTenantTx(ctx, s.pool, tenantID, pgx.ReadWrite)
	if err != nil {
		return "", time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM config.sites WHERE tenant_id = $1::uuid AND id = $2::uuid AND status <> 'retired')`, tenantID, siteID).Scan(&exists); err != nil {
		return "", time.Time{}, fmt.Errorf("validate link site: %w", err)
	}
	if !exists {
		return "", time.Time{}, ErrSiteNotFound
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO notify.whatsapp_link_codes (code_hash, tenant_id, site_id, created_by, expires_at)
		VALUES ($1, $2::uuid, $3::uuid, $4, $5)`, HashKey(code), tenantID, siteID, actorID, expiresAt); err != nil {
		return "", time.Time{}, fmt.Errorf("store whatsapp link code: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", time.Time{}, fmt.Errorf("commit whatsapp link code: %w", err)
	}
	return code, expiresAt, nil
}

func (s *PostgresWhatsAppStore) Redeem(ctx context.Context, code, waID, profileName string) (string, string, bool, error) {
	code = normalizeLinkCode(code)
	if len(code) != 8 || !validWaID(waID) {
		return "", "", false, nil
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadWrite})
	if err != nil {
		return "", "", false, fmt.Errorf("begin whatsapp link redemption: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tenantID, siteID string
	err = tx.QueryRow(ctx, `SELECT tenant_id::text, site_id::text FROM notify.redeem_whatsapp_link($1, $2, $3)`, HashKey(code), waID, profileName).Scan(&tenantID, &siteID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("redeem whatsapp link code: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", false, fmt.Errorf("commit whatsapp link redemption: %w", err)
	}
	return tenantID, siteID, true, nil
}

func (s *PostgresWhatsAppStore) Unlink(ctx context.Context, waID string) (int, error) {
	if !validWaID(waID) {
		return 0, nil
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadWrite})
	if err != nil {
		return 0, fmt.Errorf("begin whatsapp unlink: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var removed int
	if err := tx.QueryRow(ctx, `SELECT notify.unlink_whatsapp($1)`, waID).Scan(&removed); err != nil {
		return 0, fmt.Errorf("unlink whatsapp number: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit whatsapp unlink: %w", err)
	}
	return removed, nil
}

func (s *PostgresWhatsAppStore) Delete(ctx context.Context, tenantID, targetID string) error {
	tx, err := beginTenantTx(ctx, s.pool, tenantID, pgx.ReadWrite)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `DELETE FROM notify.whatsapp_targets WHERE id = $1::uuid`, targetID)
	if err != nil {
		return fmt.Errorf("delete whatsapp target: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrKeyNotFound
	}
	return tx.Commit(ctx)
}
