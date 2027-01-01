-- Append-only log of every command a book processed and the events it
-- produced. Command and events are JSON in the adapter's own stable shape.
CREATE TABLE market_records (
    id          BIGSERIAL   PRIMARY KEY,
    port        TEXT        NOT NULL,
    epoch       BIGINT      NOT NULL,
    good        TEXT        NOT NULL,
    command     JSONB       NOT NULL,
    events      JSONB       NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX market_records_book ON market_records (port, epoch, good, id);

CREATE FUNCTION market_records_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'market_records is append-only';
END;
$$;

CREATE TRIGGER market_records_append_only
    BEFORE UPDATE OR DELETE ON market_records
    FOR EACH ROW EXECUTE FUNCTION market_records_append_only();

CREATE TRIGGER market_records_no_truncate
    BEFORE TRUNCATE ON market_records
    FOR EACH STATEMENT EXECUTE FUNCTION market_records_append_only();
