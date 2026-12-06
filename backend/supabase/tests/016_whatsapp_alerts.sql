-- Disposable CI database only. Every fixture and temporary grant is rolled back.
begin;
select plan(17);

select ok((select relrowsecurity and relforcerowsecurity from pg_class where oid = 'notify.whatsapp_targets'::regclass),
  'whatsapp targets enforce row level security');
select ok((select relrowsecurity and relforcerowsecurity from pg_class where oid = 'notify.whatsapp_link_codes'::regclass),
  'whatsapp link codes enforce row level security');
select ok((select prosecdef from pg_proc where oid = 'notify.redeem_whatsapp_link(text,text,text)'::regprocedure),
  'whatsapp link redemption runs as a narrow definer function');
select ok((select prosecdef from pg_proc where oid = 'notify.unlink_whatsapp(text)'::regprocedure),
  'whatsapp STOP runs as a narrow definer function');
select ok(has_function_privilege('syncam_app', 'notify.redeem_whatsapp_link(text,text,text)', 'EXECUTE')
  and has_function_privilege('syncam_app', 'notify.unlink_whatsapp(text)', 'EXECUTE'),
  'the application role can link and unlink whatsapp numbers');
select ok(not has_function_privilege('anon', 'notify.redeem_whatsapp_link(text,text,text)', 'EXECUTE')
  and not has_function_privilege('authenticated', 'notify.redeem_whatsapp_link(text,text,text)', 'EXECUTE')
  and not has_function_privilege('anon', 'notify.unlink_whatsapp(text)', 'EXECUTE')
  and not has_function_privilege('authenticated', 'notify.unlink_whatsapp(text)', 'EXECUTE'),
  'browser roles cannot link or unlink whatsapp numbers');
select ok(not has_table_privilege('authenticated', 'notify.whatsapp_targets', 'SELECT')
  and not has_table_privilege('anon', 'notify.whatsapp_targets', 'SELECT'),
  'browser roles cannot read whatsapp numbers');

-- Disposable synthetic fixtures, rolled back with the transaction.
insert into auth.users (id, email) values ('41600000-0000-4000-8000-000000000001', 'owner@example.test');
insert into platform.operators (user_id, note) values ('41600000-0000-4000-8000-000000000001', 'test owner');
insert into identity.tenants (id, name, slug) values
 ('41600000-0000-4000-8000-000000000011', 'WhatsApp A', 'whatsapp-a'),
 ('41600000-0000-4000-8000-000000000012', 'WhatsApp B', 'whatsapp-b');
insert into config.sites (id, tenant_id, name, timezone, created_by) values
 ('41600000-0000-4000-8000-000000000021', '41600000-0000-4000-8000-000000000011', 'Shop A', 'Asia/Kolkata', 'test'),
 ('41600000-0000-4000-8000-000000000022', '41600000-0000-4000-8000-000000000012', 'Shop B', 'Asia/Kolkata', 'test');
insert into notify.whatsapp_link_codes (code_hash, tenant_id, site_id, created_by, expires_at) values
 (repeat('c', 64), '41600000-0000-4000-8000-000000000011', '41600000-0000-4000-8000-000000000021',
  'test', clock_timestamp() + interval '10 minutes'),
 (repeat('d', 64), '41600000-0000-4000-8000-000000000012', '41600000-0000-4000-8000-000000000022',
  'test', clock_timestamp() + interval '10 minutes'),
 (repeat('e', 64), '41600000-0000-4000-8000-000000000011', '41600000-0000-4000-8000-000000000021',
  'test', clock_timestamp() - interval '1 minute');

select is((select count(*)::int from notify.redeem_whatsapp_link(repeat('c', 64), '+91 98', 'Bad')), 0,
  'a malformed number links nothing');
select is((select site_id::text from notify.redeem_whatsapp_link(repeat('c', 64), '919800000210', 'Anil')),
  '41600000-0000-4000-8000-000000000021', 'a valid link code links the number to the site');
select is((select count(*)::int from notify.redeem_whatsapp_link(repeat('c', 64), '919800000210', 'Anil')), 0,
  'a link code cannot be redeemed twice');
select is((select count(*)::int from notify.redeem_whatsapp_link(repeat('e', 64), '919800000210', 'Anil')), 0,
  'an expired link code redeems nothing');
select is((select count(*)::int from notify.redeem_whatsapp_link(repeat('d', 64), '919800000210', 'Anil')), 1,
  'the same number can follow sites in another workspace');

-- The application role sees only its own workspace's numbers.
create temporary table whatsapp_observations (name text primary key, value int);
grant insert on whatsapp_observations to syncam_render;
do $$ begin
  execute format('GRANT syncam_render TO %I WITH SET TRUE', current_user);
end $$;
set local role syncam_render;
set local app.tenant_id = '41600000-0000-4000-8000-000000000011';
insert into whatsapp_observations values ('visible', (select count(*)::int from notify.whatsapp_targets));
select platform.admin_set_features('41600000-0000-4000-8000-000000000001', '41600000-0000-4000-8000-000000000031',
  '41600000-0000-4000-8000-000000000011', '{"whatsapp_alerts": true}'::jsonb);
insert into whatsapp_observations values ('stopped', notify.unlink_whatsapp('919800000210'));
reset role;

select is((select value from whatsapp_observations where name = 'visible'), 1,
  'a workspace sees only its own whatsapp numbers');
select ok((select included from identity.tenant_features
  where tenant_id = '41600000-0000-4000-8000-000000000011' and feature = 'whatsapp_alerts'),
  'the owner can add whatsapp alerts to a plan');
select is((select count(*)::int from audit.events where tenant_id = '41600000-0000-4000-8000-000000000011'
  and action = 'tenant.features.changed' and after_state = '{"whatsapp_alerts": true}'::jsonb),
  1, 'adding whatsapp alerts is recorded in the audit log');
select is((select value from whatsapp_observations where name = 'stopped'), 2,
  'STOP removes the number from every workspace');
select is((select count(*)::int from notify.whatsapp_targets where wa_id = '919800000210'), 0,
  'no links remain after STOP');

select * from finish();
rollback;
