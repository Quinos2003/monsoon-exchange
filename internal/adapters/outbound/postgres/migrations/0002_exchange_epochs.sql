-- One row per port; epoch increases every time an exchange opens the port.
CREATE TABLE exchange_epochs (
    port  TEXT   PRIMARY KEY,
    epoch BIGINT NOT NULL
);
