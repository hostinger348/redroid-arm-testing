-- +goose Up
CREATE TABLE operations_uptime (
    minute timestamptz PRIMARY KEY,
    ready boolean NOT NULL
);
CREATE TABLE operations_slo (
    indicator text NOT NULL,
    dimension text NOT NULL DEFAULT '',
    computed_at timestamptz NOT NULL,
    value double precision,
    target double precision NOT NULL,
    samples bigint NOT NULL,
    violations bigint NOT NULL,
    budget_remaining double precision,
    status text NOT NULL CHECK(status IN ('healthy','breached','unknown')),
    PRIMARY KEY(indicator,dimension)
);
CREATE TABLE operations_alerts (
    indicator text NOT NULL,
    dimension text NOT NULL DEFAULT '',
    opened_at timestamptz NOT NULL,
    resolved_at timestamptz,
    PRIMARY KEY(indicator,dimension)
);
CREATE TABLE operations_deployments (
    revision text PRIMARY KEY,
    completed_at timestamptz NOT NULL
);
CREATE TABLE operations_incidents (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id uuid NOT NULL REFERENCES tenants(id),
    profile_id uuid NOT NULL REFERENCES profiles(id),
    lease_id uuid NOT NULL UNIQUE REFERENCES leases(id),
    egress_ip inet NOT NULL,
    detected_at timestamptz NOT NULL DEFAULT now(),
    deploy_revision text,
    rollback_decision text NOT NULL,
    rationale text NOT NULL,
    postmortem text,
    prevention text,
    tenant_notified_at timestamptz,
    disclosure_alerted_at timestamptz,
    regression_sessions integer NOT NULL DEFAULT 0,
    regression_leaks integer NOT NULL DEFAULT 0,
    regression_reference text,
    resolved_at timestamptz
);
CREATE TABLE operations_quarantine (
    egress_ip inet PRIMARY KEY,
    incident_id uuid NOT NULL REFERENCES operations_incidents(id),
    expires_at timestamptz NOT NULL
);
CREATE TABLE operations_notifications (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    payload jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    delivered_at timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now()
);
-- +goose Down
DROP TABLE operations_notifications;
DROP TABLE operations_quarantine;
DROP TABLE operations_incidents;
DROP TABLE operations_deployments;
DROP TABLE operations_alerts;
DROP TABLE operations_slo;
DROP TABLE operations_uptime;
