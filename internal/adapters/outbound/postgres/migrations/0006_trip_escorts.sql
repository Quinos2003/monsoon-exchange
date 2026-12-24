-- Hired escorts travel with a caravan and raise its defence.
ALTER TABLE trips ADD COLUMN escorts BIGINT NOT NULL DEFAULT 0 CHECK (escorts >= 0);
