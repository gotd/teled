-- A forum is a supergroup whose messages are split into topics.
ALTER TABLE channels
    ADD COLUMN forum BOOLEAN NOT NULL DEFAULT FALSE;

-- topic_id is the forum topic of a channel message, NULL for General.
ALTER TABLE messages
    ADD COLUMN topic_id BIGINT;

CREATE INDEX messages_topic_idx ON messages (peer_channel_id, topic_id, channel_msg_id) WHERE topic_id IS NOT NULL;

-- channel_topics are the topics of a forum. A topic's id is the id of its
-- topicCreate service message; General is 1.
CREATE TABLE channel_topics
(
    channel_id BIGINT      NOT NULL REFERENCES channels (id) ON DELETE CASCADE,
    id         BIGINT      NOT NULL,
    title      TEXT        NOT NULL,
    icon_color INT         NOT NULL DEFAULT 0,
    creator_id BIGINT      NOT NULL,
    date       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    closed     BOOLEAN     NOT NULL DEFAULT FALSE,
    PRIMARY KEY (channel_id, id)
);

-- channel_topic_reads is a member's read state of a topic, when it differs
-- from their read state of the channel.
CREATE TABLE channel_topic_reads
(
    channel_id         BIGINT NOT NULL,
    topic_id           BIGINT NOT NULL,
    user_id            BIGINT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    read_inbox_max_id  BIGINT NOT NULL DEFAULT 0,
    read_outbox_max_id BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (channel_id, topic_id, user_id),
    FOREIGN KEY (channel_id, topic_id) REFERENCES channel_topics (channel_id, id) ON DELETE CASCADE
);
