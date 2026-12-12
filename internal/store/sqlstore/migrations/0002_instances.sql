-- A running (or runnable) mq-db instance for a database. The control plane writes the desired
-- columns; an agent writes the observed ones; the gateway writes last_request_at and run.
CREATE TABLE instances (
  database_id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL,
  mqdb_version TEXT NOT NULL,
  config TEXT NOT NULL,
  generation BIGINT NOT NULL,
  data_key TEXT NOT NULL,             -- sealed API key the gateway uses to call the instance
  run TEXT NOT NULL,                  -- running | stopped | absent
  agent_id TEXT NOT NULL DEFAULT '',  -- the agent that owns the instance; '' = unclaimed
  observed_generation BIGINT NOT NULL DEFAULT 0,
  phase TEXT NOT NULL DEFAULT '',     -- starting | running | stopped | failed | absent
  addr TEXT NOT NULL DEFAULT '',
  message TEXT NOT NULL DEFAULT '',
  reported_at BIGINT,
  last_request_at BIGINT,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL
);
CREATE INDEX instances_agent ON instances (agent_id);
