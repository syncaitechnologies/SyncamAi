-- ADR-022: WhatsApp alerts through the Meta WhatsApp Cloud API.
--
-- A client links a WhatsApp number to a site by sending "LINK <code>" from
-- that number; the code comes from the dashboard, as for Telegram. Sending
-- STOP removes the number everywhere. WhatsApp messages cost money, so
-- "whatsapp_alerts" is an add-on plan feature the platform owner grants.

ALTER TABLE identity.tenant_features DROP CONSTRAINT IF EXISTS tenant_features_feature_check;
ALTER TABLE identity.tenant_features ADD CONSTRAINT tenant_features_feature_check
    CHECK (feature IN ('zone_alerts', 'loitering', 'attendance', 'weapon', 'insights', 'whatsapp_alerts'));

ALTER TABLE config.feature_settings DROP CONSTRAINT IF EXISTS feature_settings_feature_check;
ALTER TABLE config.feature_settings ADD CONSTRAINT feature_settings_feature_check
    CHECK (feature IN ('zone_alerts', 'loitering', 'attendance', 'weapon', 'live_view', 'insights', 'whatsapp_alerts'));

CREATE TABLE IF NOT EXISTS notify.whatsapp_targets (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES identity.tenants(id),
    site_id uuid NOT NULL,
    -- WhatsApp's id for the number: the full international number, digits only.
    wa_id varchar(20) NOT NULL CHECK (wa_id ~ '^[0-9]{6,20}$'),
    profile_name varchar(256) NOT NULL DEFAULT '',
    min_severity varchar(16) NOT NULL DEFAULT 'medium'
        CHECK (min_severity IN ('low', 'medium', 'high', 'critical')),
    muted boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (tenant_id, site_id, wa_id),
    CONSTRAINT whatsapp_targets_tenant_site_fk FOREIGN KEY (tenant_id, site_id) REFERENCES config.sites (tenant_id, id)
);

CREATE INDEX IF NOT EXISTS whatsapp_targets_wa_id_idx ON notify.whatsapp_targets (wa_id);

CREATE TABLE IF NOT EXISTS notify.whatsapp_link_codes (
    code_hash char(64) PRIMARY KEY CHECK (code_hash ~ '^[0-9a-f]{64}$'),
    tenant_id uuid NOT NULL REFERENCES identity.tenants(id),
    site_id uuid NOT NULL,
    created_by varchar(128) NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    used_at timestamptz,
    CONSTRAINT whatsapp_link_codes_tenant_site_fk FOREIGN KEY (tenant_id, site_id) REFERENCES config.sites (tenant_id, id)
);

ALTER TABLE notify.whatsapp_targets ENABLE ROW LEVEL SECURITY;
ALTER TABLE notify.whatsapp_targets FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON notify.whatsapp_targets;
CREATE POLICY tenant_isolation ON notify.whatsapp_targets
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

ALTER TABLE notify.whatsapp_link_codes ENABLE ROW LEVEL SECURITY;
ALTER TABLE notify.whatsapp_link_codes FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON notify.whatsapp_link_codes;
CREATE POLICY tenant_isolation ON notify.whatsapp_link_codes
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- The incoming WhatsApp message carries only the one-time code, so redemption
-- happens before a tenant is known. The code is single-use and expires.
CREATE OR REPLACE FUNCTION notify.redeem_whatsapp_link(p_code_hash text, p_wa_id text, p_profile_name text)
RETURNS TABLE (tenant_id uuid, site_id uuid)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = ''
AS $$
#variable_conflict use_column
DECLARE
    link notify.whatsapp_link_codes%ROWTYPE;
BEGIN
    IF p_wa_id IS NULL OR p_wa_id !~ '^[0-9]{6,20}$' THEN
        RETURN;
    END IF;
    SELECT * INTO link
    FROM notify.whatsapp_link_codes AS c
    WHERE c.code_hash = p_code_hash AND c.used_at IS NULL AND c.expires_at > clock_timestamp()
    FOR UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;
    UPDATE notify.whatsapp_link_codes SET used_at = clock_timestamp() WHERE code_hash = p_code_hash;
    INSERT INTO notify.whatsapp_targets (id, tenant_id, site_id, wa_id, profile_name)
    VALUES (gen_random_uuid(), link.tenant_id, link.site_id, p_wa_id, left(coalesce(p_profile_name, ''), 256))
    ON CONFLICT (tenant_id, site_id, wa_id) DO UPDATE SET muted = false, profile_name = EXCLUDED.profile_name;
    tenant_id := link.tenant_id;
    site_id := link.site_id;
    RETURN NEXT;
END;
$$;

-- STOP from a number removes it from every site of every workspace, as
-- WhatsApp's opt-out rules require. Returns how many links were removed.
CREATE OR REPLACE FUNCTION notify.unlink_whatsapp(p_wa_id text)
RETURNS integer
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = ''
AS $$
DECLARE
    removed integer;
BEGIN
    DELETE FROM notify.whatsapp_targets AS t WHERE t.wa_id = p_wa_id;
    GET DIAGNOSTICS removed = ROW_COUNT;
    RETURN removed;
END;
$$;

REVOKE ALL ON FUNCTION notify.redeem_whatsapp_link(text, text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION notify.unlink_whatsapp(text) FROM PUBLIC;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') AND EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
        EXECUTE 'REVOKE ALL ON FUNCTION notify.redeem_whatsapp_link(text, text, text) FROM anon, authenticated';
        EXECUTE 'REVOKE ALL ON FUNCTION notify.unlink_whatsapp(text) FROM anon, authenticated';
        EXECUTE 'REVOKE ALL ON notify.whatsapp_targets, notify.whatsapp_link_codes FROM anon, authenticated';
    END IF;
END;
$$;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'syncam_app') THEN
        EXECUTE 'GRANT SELECT, INSERT, UPDATE, DELETE ON notify.whatsapp_targets TO syncam_app';
        EXECUTE 'GRANT SELECT, INSERT, UPDATE ON notify.whatsapp_link_codes TO syncam_app';
        EXECUTE 'GRANT EXECUTE ON FUNCTION notify.redeem_whatsapp_link(text, text, text) TO syncam_app';
        EXECUTE 'GRANT EXECUTE ON FUNCTION notify.unlink_whatsapp(text) TO syncam_app';
    END IF;
END;
$$;

-- Same as 20261126090000_insights_feature.sql with 'whatsapp_alerts' allowed.
CREATE OR REPLACE FUNCTION platform.admin_set_features(p_actor uuid, p_request_id uuid, p_tenant uuid, p_changes jsonb)
RETURNS void
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = ''
AS $$
DECLARE
    v_before jsonb;
    v_after jsonb;
    v_key text;
    v_value jsonb;
    v_occurred_at timestamptz := clock_timestamp();
    v_occurred_at_text text;
    v_chain_date date;
    v_previous_hash bytea;
    v_payload_text text;
    v_payload_hash bytea;
    v_record_hash bytea;
BEGIN
    IF p_actor IS NULL OR NOT EXISTS (SELECT 1 FROM platform.operators AS o WHERE o.user_id = p_actor) THEN
        RAISE EXCEPTION 'not a platform operator' USING ERRCODE = '42501';
    END IF;
    IF p_request_id IS NULL OR p_tenant IS NULL OR jsonb_typeof(p_changes) IS DISTINCT FROM 'object' OR p_changes = '{}'::jsonb THEN
        RAISE EXCEPTION 'nothing to change' USING ERRCODE = '22023';
    END IF;
    FOR v_key, v_value IN SELECT key, value FROM jsonb_each(p_changes) LOOP
        IF v_key NOT IN ('zone_alerts', 'loitering', 'attendance', 'weapon', 'insights', 'whatsapp_alerts') THEN
            RAISE EXCEPTION 'unknown feature %', v_key USING ERRCODE = '22023';
        END IF;
        IF jsonb_typeof(v_value) IS DISTINCT FROM 'boolean' THEN
            RAISE EXCEPTION 'feature % must be true or false', v_key USING ERRCODE = '22023';
        END IF;
    END LOOP;

    PERFORM set_config('app.tenant_id', p_tenant::text, true);
    PERFORM 1 FROM identity.tenants AS t WHERE t.id = p_tenant FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'workspace not found' USING ERRCODE = 'P0002';
    END IF;
    SELECT coalesce(jsonb_object_agg(f.feature, f.included), '{}'::jsonb) INTO v_before
    FROM identity.tenant_features AS f WHERE f.tenant_id = p_tenant;

    INSERT INTO identity.tenant_features (tenant_id, feature, included, updated_at)
    SELECT p_tenant, c.key, (c.value)::text::boolean, v_occurred_at
    FROM jsonb_each(p_changes) AS c
    ON CONFLICT (tenant_id, feature) DO UPDATE
    SET included = EXCLUDED.included, updated_at = EXCLUDED.updated_at;

    SELECT coalesce(jsonb_object_agg(f.feature, f.included), '{}'::jsonb) INTO v_after
    FROM identity.tenant_features AS f WHERE f.tenant_id = p_tenant;

    v_chain_date := (v_occurred_at AT TIME ZONE 'UTC')::date;
    PERFORM pg_advisory_xact_lock(hashtextextended(p_tenant::text || ':' || to_char(v_chain_date, 'YYYY-MM-DD'), 0));
    SELECT e.record_hash INTO v_previous_hash
    FROM audit.events AS e
    WHERE e.tenant_id = p_tenant AND e.chain_date = v_chain_date
    ORDER BY e.chain_sequence DESC LIMIT 1;
    v_previous_hash := coalesce(v_previous_hash, decode(repeat('00', 32), 'hex'));
    v_occurred_at_text := regexp_replace(
        regexp_replace(to_char(v_occurred_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), '(\.\d*?)0+Z$', '\1Z'),
        '\.Z$', 'Z');
    v_payload_text :=
        '{"version":1,"tenant_id":' || to_json(p_tenant::text)::text ||
        ',"actor_id":' || to_json('operator:' || p_actor::text)::text ||
        ',"action":"tenant.features.changed"' ||
        ',"resource_type":"tenant"' ||
        ',"resource_id":' || to_json(p_tenant::text)::text ||
        ',"request_id":' || to_json(p_request_id::text)::text ||
        ',"occurred_at":' || to_json(v_occurred_at_text)::text ||
        ',"before_state":' || v_before::text ||
        ',"after_state":' || v_after::text ||
        '}';
    v_payload_hash := extensions.digest(convert_to(v_payload_text, 'UTF8'), 'sha256');
    v_record_hash := extensions.digest(v_previous_hash || v_payload_hash || convert_to(v_occurred_at_text, 'UTF8'), 'sha256');
    INSERT INTO audit.events (
        event_id, tenant_id, chain_date, occurred_at, actor_id, action,
        resource_type, resource_id, request_id, before_state, after_state,
        canonical_payload, canonical_payload_bytes, previous_hash, record_hash
    ) VALUES (
        pg_catalog.gen_random_uuid(), p_tenant, v_chain_date, v_occurred_at,
        'operator:' || p_actor::text, 'tenant.features.changed', 'tenant', p_tenant::text, p_request_id,
        v_before, v_after, v_payload_text::jsonb, convert_to(v_payload_text, 'UTF8'),
        v_previous_hash, v_record_hash
    );
END;
$$;
