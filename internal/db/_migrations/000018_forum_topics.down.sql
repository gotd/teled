DROP TABLE channel_topic_reads;
DROP TABLE channel_topics;
DROP INDEX messages_topic_idx;
ALTER TABLE messages
    DROP COLUMN topic_id;
ALTER TABLE channels
    DROP COLUMN forum;
