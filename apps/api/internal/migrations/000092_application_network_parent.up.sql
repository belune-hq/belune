-- Network sharing: an application ("child") runs inside another application's
-- ("parent") network namespace. Additive only.
--
-- TWO columns, because saving the setting does nothing until the child deploys:
--   network_parent_id  what the operator asked for;
--   network_joined_id  what the child's container was last actually created in.
-- Routing follows the second, so a route never moves ahead of the container.
--
-- SET NULL, not CASCADE or RESTRICT: deleting a parent is refused by the API, and a
-- project delete, which removes every application at once, must not fail on it.
ALTER TABLE applications
    ADD COLUMN network_parent_id UUID REFERENCES applications(id) ON DELETE SET NULL,
    ADD COLUMN network_joined_id UUID REFERENCES applications(id) ON DELETE SET NULL;

CREATE INDEX idx_applications_network_parent ON applications(network_parent_id) WHERE network_parent_id IS NOT NULL;
CREATE INDEX idx_applications_network_joined ON applications(network_joined_id) WHERE network_joined_id IS NOT NULL;
