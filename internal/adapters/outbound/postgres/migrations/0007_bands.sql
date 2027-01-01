-- Raider bands, one per owner. Positions are saved every few seconds.
CREATE TABLE bands (
    owner    TEXT   PRIMARY KEY,
    id       TEXT   NOT NULL,
    pos_x    BIGINT NOT NULL,
    pos_y    BIGINT NOT NULL,
    target_x BIGINT NOT NULL,
    target_y BIGINT NOT NULL,
    ready_at BIGINT NOT NULL
);
