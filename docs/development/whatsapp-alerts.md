# WhatsApp alerts: one-time setup

SyncCam sends alerts to WhatsApp through Meta's WhatsApp Cloud API
([ADR-022](../adr/ADR-022-whatsapp-alerts.md)). The platform owner does this
setup once; after that, clients link their own numbers from
**Configuration → WhatsApp alerts**.

Until the environment variables below are set, WhatsApp stays off and its
dashboard step is hidden.

## 1. Meta business and app

1. In [Meta Business Suite](https://business.facebook.com), create (or use)
   the company's business portfolio and complete business verification.
2. In [Meta for Developers](https://developers.facebook.com/apps), create an
   app of type **Business** and add the **WhatsApp** product.
3. Under **WhatsApp → API setup**, add the phone number SyncCam will send
   from. It must not be registered in the WhatsApp or WhatsApp Business phone
   app. Note its **Phone number ID**.
4. Set a display name for the number and wait for Meta to approve it.
5. In **Business settings → Users → System users**, create a system user with
   the **Admin** role, assign it the app and the WhatsApp account with full
   control, and generate a **permanent token** with the
   `whatsapp_business_messaging` and `whatsapp_business_management`
   permissions.
6. In **App settings → Basic**, note the **App secret**.
7. Add a payment method to the WhatsApp account: alert templates are
   *Utility* messages, which Meta charges per message.

## 2. Message templates

In **WhatsApp Manager → Message templates**, create these two templates, both
category **Utility**, language **English** (code `en`; if you choose another
language, set `SYNCAM_WHATSAPP_TEMPLATE_LANG` to its code). The variables must
stay in this order, because the server fills them in this order.

### `syncam_alert_photo`

- **Header:** Image (use any sample photo when submitting).
- **Body:**

  ```text
  🚨 {{1}} at {{2}}, {{3}}
  Camera: {{4}}
  Time: {{5}}
  Severity: {{6}}

  Open the SyncCam dashboard to review it. Reply STOP to stop these alerts.
  ```

### `syncam_alert`

- **Header:** none.
- **Body:** the same text as above.

Sample values for Meta's review: `Intrusion`, `Back yard`, `Main warehouse`,
`Gate 1`, `6 Dec, 11:42 PM`, `HIGH`.

Approval usually takes minutes to a few hours.

## 3. Webhook

1. In the app, open **WhatsApp → Configuration → Webhook** and click **Edit**.
2. **Callback URL:** `https://syncam-api.onrender.com/v1/webhooks/whatsapp`
3. **Verify token:** a long random string you make up. Use the same value for
   `SYNCAM_WHATSAPP_VERIFY_TOKEN` below; set that variable on Render **first**,
   or Meta's check fails.
4. Click **Verify and save**, then subscribe to the **messages** field.

## 4. Render environment variables

Set these on the `syncam-api` service. Type the secret values yourself; never
paste them into chat or commit them.

| Variable | Value |
| --- | --- |
| `SYNCAM_WHATSAPP_TOKEN` | The permanent system-user token |
| `SYNCAM_WHATSAPP_PHONE_NUMBER_ID` | The phone number ID from step 1.3 |
| `SYNCAM_WHATSAPP_NUMBER` | The sending number with country code, e.g. `919000000000` (spaces and `+` are ignored) |
| `SYNCAM_WHATSAPP_APP_SECRET` | The app secret from step 1.6 |
| `SYNCAM_WHATSAPP_VERIFY_TOKEN` | The verify token from step 3 |
| `SYNCAM_WHATSAPP_TEMPLATE_LANG` | Optional, default `en` |
| `SYNCAM_WHATSAPP_COOLDOWN_SECONDS` | Optional, 1–3600, default 60: the shortest gap between two messages for the same zone and event type |

If the token is set but any of the next four is missing, the server refuses
to start, so a half-configured WhatsApp cannot fail silently.

## 5. Give a client WhatsApp

1. In **Owner admin**, tick **WhatsApp alerts** for the client's workspace.
2. The client opens **Configuration → WhatsApp alerts**, clicks **Link a
   WhatsApp number**, scans the QR code with the phone that should get alerts
   and presses **Send**. WhatsApp replies "✅ Linked".
3. The client can switch WhatsApp off on the **Features** page, remove a
   number in Configuration, or send **STOP** from the phone.

## Troubleshooting

- **No reply to `LINK`:** check the webhook subscription to `messages` and
  the Render logs for `whatsapp` lines. A 401 in Meta's webhook log means the
  app secret on Render is wrong.
- **Linked, but no alerts:** check that the plan includes WhatsApp alerts and
  the switch is on, that the alert's severity reaches the number's minimum
  (medium by default), and that both templates are approved. Render logs show
  `whatsapp delivery failed` with Meta's reason.
