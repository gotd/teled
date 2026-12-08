-- message_reactions holds each user's reaction to a message: one per user,
-- a new one replaces the old.
CREATE TABLE message_reactions
(
    global_id BIGINT      NOT NULL REFERENCES messages (global_id) ON DELETE CASCADE,
    user_id   BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    reaction  TEXT        NOT NULL,
    date      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (global_id, user_id)
);
