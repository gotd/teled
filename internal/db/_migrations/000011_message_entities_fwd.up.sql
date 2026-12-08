-- entities keeps the sender's formatting (TL-encoded message entities); NULL
-- when the sender gave none. fwd_* mark a forwarded message's origin.
ALTER TABLE messages
    ADD COLUMN entities         BYTEA,
    ADD COLUMN fwd_from_user_id BIGINT REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN fwd_date         TIMESTAMPTZ;
