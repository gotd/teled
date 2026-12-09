-- reply_markup is a bot's keyboard attached to the message, TL-encoded.
ALTER TABLE messages
    ADD COLUMN reply_markup BYTEA;
