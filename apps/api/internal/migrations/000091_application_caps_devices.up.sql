-- Additional Linux capabilities and host devices for an application's containers
-- (the VPN-client pattern: NET_ADMIN plus /dev/net/tun). Additive only: every
-- existing row gets two empty lists, which is exactly what it ran with before.
--
-- Both are admin-set. The allowlists live in internal/privileges, not in a CHECK, so
-- they can grow without a migration.
ALTER TABLE applications
    ADD COLUMN additional_capabilities TEXT[] NOT NULL DEFAULT '{}',
    ADD COLUMN devices TEXT[] NOT NULL DEFAULT '{}';
