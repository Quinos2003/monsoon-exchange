-- Guilds, membership (one guild per player) and port control.
CREATE TABLE guilds (
    name       TEXT        PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE guild_members (
    player TEXT PRIMARY KEY,
    guild  TEXT NOT NULL REFERENCES guilds (name)
);

CREATE INDEX guild_members_guild ON guild_members (guild);

CREATE TABLE port_control (
    port    TEXT   PRIMARY KEY,
    guild   TEXT   NOT NULL REFERENCES guilds (name),
    stake   BIGINT NOT NULL CHECK (stake > 0),
    tax_bps BIGINT NOT NULL CHECK (tax_bps BETWEEN 0 AND 500)
);
