-- The server refreshes the roles of a session from Keycloak after an interval.
ALTER TABLE sessions ADD COLUMN roles_checked_at timestamptz NOT NULL DEFAULT now();
