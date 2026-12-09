-- linked_chat_id links a broadcast channel with its discussion group, both
-- ways.
ALTER TABLE channels
    ADD COLUMN linked_chat_id BIGINT REFERENCES channels (id) ON DELETE SET NULL;

-- A channel post copied to the channel's discussion group, shown as sent by
-- the channel. The copy is the first message of the post's comment thread.
ALTER TABLE messages
    ADD COLUMN fwd_from_channel_id BIGINT,
    ADD COLUMN fwd_channel_post    BIGINT;

CREATE INDEX messages_fwd_post_idx ON messages (peer_channel_id, fwd_from_channel_id, fwd_channel_post)
    WHERE fwd_from_channel_id IS NOT NULL;

-- channel_topic_reads also holds the read state of reply threads, which
-- are not topics.
ALTER TABLE channel_topic_reads
    DROP CONSTRAINT channel_topic_reads_channel_id_topic_id_fkey,
    ADD FOREIGN KEY (channel_id) REFERENCES channels (id) ON DELETE CASCADE;
