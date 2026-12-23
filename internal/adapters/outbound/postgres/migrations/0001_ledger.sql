-- Ledger journal, postings and balances.

CREATE TABLE ledger_entries (
    seq         BIGSERIAL   PRIMARY KEY,
    actor       TEXT        NOT NULL,
    idem_key    TEXT        NOT NULL,
    kind        TEXT        NOT NULL,
    fingerprint TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT ledger_entries_actor_key_unique UNIQUE (actor, idem_key)
);

CREATE TABLE ledger_postings (
    seq     BIGINT NOT NULL REFERENCES ledger_entries (seq),
    account TEXT   NOT NULL,
    asset   TEXT   NOT NULL,
    amount  BIGINT NOT NULL CHECK (amount <> 0),
    PRIMARY KEY (seq, account, asset)
);

CREATE INDEX ledger_postings_account ON ledger_postings (account, asset);

-- Only system accounts may go negative; the adapter checks first and maps
-- a violation of this constraint to ErrNegativeBalance as a last backstop.
CREATE TABLE ledger_balances (
    account TEXT   NOT NULL,
    asset   TEXT   NOT NULL,
    balance BIGINT NOT NULL,
    PRIMARY KEY (account, asset),
    CONSTRAINT ledger_balances_non_negative CHECK (balance >= 0 OR account LIKE 'system:%')
);
