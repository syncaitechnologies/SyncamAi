# ADR-022: WhatsApp alerts

## Status

Proposed on 2026-12-06.

## Context

Clients in India expect alerts on WhatsApp. SyncCam sends them only to the
dashboard and Telegram. Every WhatsApp message a business sends costs money,
and WhatsApp only delivers business-initiated messages as templates Meta has
approved.

## Decision

1. **Meta's WhatsApp Cloud API, called directly.** No reseller: the server
   uploads the alert snapshot (`POST /{phone_number_id}/media`) and sends an
   approved template (`POST /{phone_number_id}/messages`).
   - `syncam_alert_photo` has the snapshot as its image header; `syncam_alert`
     is the text-only fallback when an alert has no snapshot or the upload
     fails. Both take the same six body parameters: title, zone, site,
     camera, local time and severity.
   - The access token, app secret and verify token are server secrets in
     Render environment variables. Without the token WhatsApp is off and its
     routes answer 503, as Telegram does.
2. **People link a number by sending a code.** The dashboard creates an
   8-character code (15 minutes, stored hashed) and shows a `wa.me` QR code
   with `LINK <code>` ready to send. Meta's signed webhook
   (`/v1/webhooks/whatsapp`, HMAC-SHA256 with the app secret) delivers the
   message; `notify.redeem_whatsapp_link` links the sender's number and the
   server replies inside WhatsApp's 24-hour reply window, so no template is
   needed for the reply. SyncCam never asks anyone to type a phone number.
3. **STOP removes the number everywhere.** `notify.unlink_whatsapp` deletes
   the number from every site of every workspace, as WhatsApp's opt-out rules
   require.
4. **The owner sells it per plan.** `whatsapp_alerts` is an add-on feature
   (ADR-019, ADR-021): no plan includes it unless the owner adds it on the
   owner admin screen, and the client can switch it off on the Features page.
   Creating a link code answers 403 `FEATURE_NOT_INCLUDED` without it, and the
   notifier sends nothing unless the feature is included and on; if the
   feature lookup fails it sends nothing (fail closed, since messages cost
   money).
5. **Numbers stay on the server.** Browsers only ever see a masked number,
   such as `+9198•••••210`.
6. **Channels run side by side.** `alerting.Notifiers` tells Telegram and
   WhatsApp about each alert at the same time, so a slow channel does not
   delay the other. WhatsApp has its own cooldown (default 60 seconds per
   zone and event type) to keep message costs down.

## Consequences

- The platform owner must complete Meta's business setup and get both
  templates approved before any message is sent
  ([setup guide](../development/whatsapp-alerts.md)).
- Box offline/online notices are not sent on WhatsApp; they would need a
  third approved template.
- Linking and unlinking numbers is not in the audit log, the same as
  Telegram; both channels should gain audit entries together.
- Uploaded snapshots stay with Meta for up to 30 days, under Meta's policy;
  the privacy page says so.
