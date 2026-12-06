-- ADR-022: WhatsApp alerts become a plan feature. Mirrors the constraint
-- changes of the Supabase migration 20261206090000_whatsapp_alerts.sql; the
-- notify tables and the owner routine live only in Supabase.
ALTER TABLE identity.tenant_features DROP CONSTRAINT IF EXISTS tenant_features_feature_check;
ALTER TABLE identity.tenant_features ADD CONSTRAINT tenant_features_feature_check
    CHECK (feature IN ('zone_alerts', 'loitering', 'attendance', 'weapon', 'insights', 'whatsapp_alerts'));

ALTER TABLE config.feature_settings DROP CONSTRAINT IF EXISTS feature_settings_feature_check;
ALTER TABLE config.feature_settings ADD CONSTRAINT feature_settings_feature_check
    CHECK (feature IN ('zone_alerts', 'loitering', 'attendance', 'weapon', 'live_view', 'insights', 'whatsapp_alerts'));
