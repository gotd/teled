-- chats are basic groups. Their messages are copied to every member like the
-- messages of a private chat, with the member's own local id and pts.
CREATE TABLE chats
(
    id         BIGSERIAL   PRIMARY KEY,
    title      TEXT        NOT NULL,
    creator_id BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    date       TIMESTAMPTZ NOT NULL DEFAULT now(),
    version    INT         NOT NULL DEFAULT 1
);

CREATE TABLE chat_members
(
    chat_id    BIGINT      NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    user_id    BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    inviter_id BIGINT      NOT NULL,
    date       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (chat_id, user_id)
);

-- A message is in a private chat (peer_user_id) or a group (peer_chat_id).
ALTER TABLE messages
    ALTER COLUMN peer_user_id DROP NOT NULL,
    ADD COLUMN peer_chat_id BIGINT REFERENCES chats (id) ON DELETE CASCADE,
    ADD COLUMN action       BYTEA,
    ADD CONSTRAINT messages_peer_check CHECK ((peer_user_id IS NULL) <> (peer_chat_id IS NULL));

-- Dialogs are keyed by peer keys: a user id, or the negated id of a group.
ALTER TABLE dialog_folders
    DROP CONSTRAINT dialog_folders_peer_user_id_fkey;
ALTER TABLE dialog_folders
    RENAME COLUMN peer_user_id TO peer;
ALTER TABLE drafts
    RENAME COLUMN peer_user_id TO peer;
