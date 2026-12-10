-- Garages, their settings (with a change log) and paired devices.
-- Account IDs (updated_by, created_by, …) refer to the accounts
-- service's database and are not foreign keys.

CREATE TABLE garages (
    id         UUID PRIMARY KEY,
    name       TEXT NOT NULL CHECK (btrim(name) <> '' AND length(name) <= 200),
    address    TEXT NOT NULL DEFAULT '' CHECK (length(address) <= 500),
    phone      TEXT NOT NULL DEFAULT '' CHECK (length(phone) <= 50),
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    updated_by UUID
);

CREATE TABLE garage_settings (
    garage_id                  UUID PRIMARY KEY REFERENCES garages(id),
    incoming_transfers_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    updated_by                 UUID NOT NULL,
    updated_at                 TIMESTAMPTZ NOT NULL
);

CREATE TABLE garage_settings_audit (
    id              BIGSERIAL PRIMARY KEY,
    garage_id       UUID NOT NULL REFERENCES garages(id),
    setting         TEXT NOT NULL,
    old_value       TEXT,
    new_value       TEXT NOT NULL,
    changed_by      UUID NOT NULL,
    changed_by_name TEXT NOT NULL,      -- display name at the time, from the token
    changed_at      TIMESTAMPTZ NOT NULL
);

CREATE INDEX garage_settings_audit_garage ON garage_settings_audit (garage_id, id DESC);

CREATE TABLE garage_devices (
    id              UUID PRIMARY KEY,
    garage_id       UUID NOT NULL REFERENCES garages(id),
    relay_client_id TEXT NOT NULL CHECK (btrim(relay_client_id) <> '' AND length(relay_client_id) <= 100),
    label           TEXT NOT NULL CHECK (btrim(label) <> '' AND length(label) <= 200),
    kind            TEXT NOT NULL CHECK (kind IN ('phone', 'adapter')),
    created_at      TIMESTAMPTZ NOT NULL,
    created_by      UUID NOT NULL,
    retired_at      TIMESTAMPTZ,
    retired_by      UUID
);

-- A relay client belongs to at most one garage at a time.
CREATE UNIQUE INDEX garage_devices_active_client ON garage_devices (relay_client_id) WHERE retired_at IS NULL;
CREATE INDEX garage_devices_garage ON garage_devices (garage_id);
