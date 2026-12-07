-- Target agents (docs/adr/0015-target-agents-for-helm-and-compose.md).

-- One row per deployment that a target agent runs. A claim belongs to one
-- agent process (run); the agent acks it before it starts.
CREATE TABLE agent_jobs (
    deployment_id     BIGINT PRIMARY KEY REFERENCES deployments (id) ON DELETE CASCADE,
    target            TEXT        NOT NULL,
    spec              JSONB       NOT NULL,
    deadline          TIMESTAMPTZ NOT NULL,
    min_agent_version TEXT        NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    claimed_by        TEXT        NOT NULL DEFAULT '', -- run id
    claimed_host      TEXT        NOT NULL DEFAULT '',
    claim             TEXT        NOT NULL DEFAULT '',
    claimed_at        TIMESTAMPTZ,
    acked_at          TIMESTAMPTZ,
    done              BOOLEAN     NOT NULL DEFAULT false,
    finished_by       TEXT        NOT NULL DEFAULT '' CHECK (finished_by IN ('', 'agent', 'server')),
    succeeded         BOOLEAN     NOT NULL DEFAULT false,
    message           TEXT        NOT NULL DEFAULT '',
    revision          INTEGER     NOT NULL DEFAULT 0,
    finished_at       TIMESTAMPTZ
);
CREATE INDEX agent_jobs_open ON agent_jobs (target, created_at) WHERE NOT done;

-- Log chunks at byte offsets; a retried chunk has the same offset.
CREATE TABLE agent_log (
    deployment_id BIGINT NOT NULL REFERENCES agent_jobs (deployment_id) ON DELETE CASCADE,
    "offset"      BIGINT NOT NULL,
    data          BYTEA  NOT NULL,
    PRIMARY KEY (deployment_id, "offset")
);

-- One row per agent process.
CREATE TABLE agent_status (
    target       TEXT        NOT NULL,
    run          TEXT        NOT NULL,
    host         TEXT        NOT NULL,
    slots        INTEGER     NOT NULL,
    version      TEXT        NOT NULL,
    stream       TEXT        NOT NULL, -- the stream that currently holds the run
    checks       JSONB       NOT NULL DEFAULT '[]',
    connected_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (target, run)
);

-- The last install state per target and slot.
CREATE TABLE agent_target_state (
    target      TEXT        NOT NULL,
    slot        TEXT        NOT NULL,
    report      JSONB       NOT NULL,
    reported_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (target, slot)
);

-- The Helm revision a target agent reported for a successful deploy, so
-- drift shows a release changed by hand after it.
ALTER TABLE deployments ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
