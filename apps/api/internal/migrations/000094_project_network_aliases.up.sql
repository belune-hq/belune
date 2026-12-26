-- The extra name an application or database answers to on its project network.
-- One table for both, so a name is unique within a project across the two:
-- Docker allows duplicates and would split traffic between them.
CREATE TABLE project_network_aliases (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id     UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    alias          TEXT NOT NULL,
    application_id UUID UNIQUE REFERENCES applications(id) ON DELETE CASCADE,
    database_id    UUID UNIQUE REFERENCES databases(id) ON DELETE CASCADE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (project_id, alias),
    CONSTRAINT network_alias_one_owner CHECK (num_nonnulls(application_id, database_id) = 1)
);
