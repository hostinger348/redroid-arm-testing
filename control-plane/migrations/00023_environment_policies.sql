-- +goose Up
CREATE TABLE environment_policies (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    version integer NOT NULL CHECK(version>0),
    document jsonb NOT NULL CHECK(jsonb_typeof(document)='object'),
    state text NOT NULL DEFAULT 'draft' CHECK(state IN ('draft','reviewed','signed','staging','canary','active','superseded','rolled_back')),
    signature text,
    created_by uuid NOT NULL REFERENCES users(id),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE(tenant_id,version),
    UNIQUE(tenant_id,id)
);
CREATE UNIQUE INDEX environment_policies_active_idx ON environment_policies(tenant_id,(document->>'target_platform'),(document->>'android_version')) WHERE state='active';
CREATE TABLE environment_policy_trials (
    tenant_id uuid NOT NULL,
    policy_id uuid NOT NULL,
    profile_id uuid NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    phase text NOT NULL CHECK(phase IN ('staging','canary')),
    assigned_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY(policy_id,phase,profile_id),
    FOREIGN KEY(tenant_id,policy_id) REFERENCES environment_policies(tenant_id,id) ON DELETE CASCADE
);
CREATE TABLE environment_policy_history (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id uuid NOT NULL,
    policy_id uuid NOT NULL,
    actor_id uuid NOT NULL REFERENCES users(id),
    action text NOT NULL,
    details jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY(tenant_id,policy_id) REFERENCES environment_policies(tenant_id,id) ON DELETE CASCADE
);
-- +goose Down
DROP TABLE environment_policy_history;
DROP TABLE environment_policy_trials;
DROP TABLE environment_policies;
