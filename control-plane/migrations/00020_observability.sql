-- +goose Up
CREATE TABLE telemetry_http_minute (
    minute timestamptz NOT NULL,
    method text NOT NULL,
    route text NOT NULL,
    status integer NOT NULL,
    bucket_ms integer NOT NULL,
    samples bigint NOT NULL DEFAULT 0,
    duration_ms double precision NOT NULL DEFAULT 0,
    PRIMARY KEY (minute,method,route,status,bucket_ms)
);
CREATE TABLE telemetry_devices (
    lease_id uuid PRIMARY KEY REFERENCES leases(id) ON DELETE CASCADE,
    worker_id uuid NOT NULL REFERENCES workers(id),
    profile_id uuid NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    sampled_at timestamptz NOT NULL DEFAULT now(),
    cpu_seconds double precision NOT NULL CHECK(cpu_seconds>=0),
    memory_bytes bigint NOT NULL CHECK(memory_bytes>=0),
    rx_bytes bigint NOT NULL CHECK(rx_bytes>=0),
    tx_bytes bigint NOT NULL CHECK(tx_bytes>=0),
    gateway_latency_ms double precision CHECK(gateway_latency_ms>=0),
    gateway_up boolean NOT NULL
);
CREATE TABLE telemetry_gateway_latency (
    profile_id uuid NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    bucket_ms integer NOT NULL,
    samples bigint NOT NULL DEFAULT 0,
    duration_ms double precision NOT NULL DEFAULT 0,
    PRIMARY KEY(profile_id,bucket_ms)
);
-- +goose Down
DROP TABLE telemetry_gateway_latency;
DROP TABLE telemetry_devices;
DROP TABLE telemetry_http_minute;
