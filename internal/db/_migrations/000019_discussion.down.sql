DELETE FROM channel_topic_reads r
WHERE NOT EXISTS (SELECT 1 FROM channel_topics t WHERE t.channel_id = r.channel_id AND t.id = r.topic_id);
ALTER TABLE channel_topic_reads
    DROP CONSTRAINT channel_topic_reads_channel_id_fkey,
    ADD FOREIGN KEY (channel_id, topic_id) REFERENCES channel_topics (channel_id, id) ON DELETE CASCADE;
DROP INDEX messages_fwd_post_idx;
ALTER TABLE messages
    DROP COLUMN fwd_channel_post,
    DROP COLUMN fwd_from_channel_id;
ALTER TABLE channels
    DROP COLUMN linked_chat_id;
