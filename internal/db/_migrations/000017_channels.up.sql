-- channels are broadcast channels and supergroups. Their messages are not
-- copied to the members: they have one id and pts sequence per channel.
CREATE TABLE channels
(
    id             BIGSERIAL   PRIMARY KEY,
    access_hash    BIGINT      NOT NULL,
    title          TEXT        NOT NULL,
    about          TEXT        NOT NULL DEFAULT '',
    username       TEXT,
    megagroup      BOOLEAN     NOT NULL,
    creator_id     BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    date           TIMESTAMPTZ NOT NULL DEFAULT now(),
    pts            INT         NOT NULL DEFAULT 0,
    top_message_id BIGINT      NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX channels_username_idx ON channels (lower(username)) WHERE username IS NOT NULL;

CREATE TABLE channel_members
(
    channel_id         BIGINT      NOT NULL REFERENCES channels (id) ON DELETE CASCADE,
    user_id            BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    inviter_id         BIGINT      NOT NULL,
    role               TEXT        NOT NULL,
    date               TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    read_inbox_max_id  BIGINT      NOT NULL DEFAULT 0,
    read_outbox_max_id BIGINT      NOT NULL DEFAULT 0,
    PRIMARY KEY (channel_id, user_id)
);

CREATE INDEX channel_members_user_idx ON channel_members (user_id);

-- A message is in a private chat, a group or a channel.
ALTER TABLE messages
    DROP CONSTRAINT messages_peer_check,
    ADD COLUMN peer_channel_id BIGINT REFERENCES channels (id) ON DELETE CASCADE,
    ADD COLUMN channel_msg_id  BIGINT,
    ADD COLUMN pinned          BOOLEAN NOT NULL DEFAULT FALSE,
    ADD CONSTRAINT messages_peer_check CHECK (num_nonnulls(peer_user_id, peer_chat_id, peer_channel_id) = 1);

CREATE UNIQUE INDEX messages_channel_idx ON messages (peer_channel_id, channel_msg_id) WHERE peer_channel_id IS NOT NULL;

CREATE TABLE channel_updates_log
(
    channel_id BIGINT      NOT NULL REFERENCES channels (id) ON DELETE CASCADE,
    pts        INT         NOT NULL,
    pts_count  INT         NOT NULL,
    type       TEXT        NOT NULL,
    global_id  BIGINT,
    extra      JSONB,
    date       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (channel_id, pts)
);
