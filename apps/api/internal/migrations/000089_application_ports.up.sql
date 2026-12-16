-- TCP/UDP ports an application accepts from outside, served by a per-application
-- layer-4 proxy container. A separate table, not a column on applications: the
-- list is replaced as a whole and has per-row fields (protocol, access, allowlist)
-- that a column could only hold as unqueryable JSON, and the install-wide
-- uniqueness below has to be enforced by an index. Not domains either: a domain is
-- an HTTP route in Caddy's table, and a row here must never be mistaken for one by
-- the reconciler's "every hostname is a route" invariant.
CREATE TABLE application_ports (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    application_id UUID NOT NULL REFERENCES applications(id) ON DELETE CASCADE,
    protocol       TEXT NOT NULL CHECK (protocol IN ('tcp', 'udp')),
    host_port      INTEGER NOT NULL CHECK (host_port BETWEEN 1 AND 65535),
    container_port INTEGER NOT NULL CHECK (container_port BETWEEN 1 AND 65535),
    access         TEXT NOT NULL DEFAULT 'local' CHECK (access IN ('local', 'public')),
    allow_cidrs    TEXT[] NOT NULL DEFAULT '{}',
    created_by     UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
-- Install-wide because there is one host today: two applications cannot publish
-- the same protocol and port. Multi-server (0.5.0) scopes this per server.
-- TCP and UDP on one number are two rows (DNS needs both).
CREATE UNIQUE INDEX idx_application_ports_host
    ON application_ports(protocol, host_port);
CREATE INDEX idx_application_ports_app
    ON application_ports(application_id);
