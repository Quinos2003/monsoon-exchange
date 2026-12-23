-- Registered players and the sha256 of each player's secret.
CREATE TABLE players (
    name          TEXT        PRIMARY KEY,
    secret_sha256 BYTEA       NOT NULL CHECK (length(secret_sha256) = 32),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
