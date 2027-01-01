-- Caravan trips. A trip fixes every position along its route, so this
-- table is the whole state the world needs to resume.
CREATE TABLE trips (
    id         BIGSERIAL   PRIMARY KEY,
    owner      TEXT        NOT NULL,
    route_from TEXT        NOT NULL,
    route_to   TEXT        NOT NULL,
    sea        BOOLEAN     NOT NULL,
    path       JSONB       NOT NULL,
    depart     BIGINT      NOT NULL,
    speed      BIGINT      NOT NULL,
    cargo      JSONB       NOT NULL,
    -- Must match ports.TripStatus: a new status needs a migration.
    status     TEXT        NOT NULL CHECK (status IN ('loading', 'travelling', 'arrived', 'cancelled')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX trips_active ON trips (id) WHERE status IN ('loading', 'travelling');
