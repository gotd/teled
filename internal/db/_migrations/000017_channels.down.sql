DROP TABLE channel_updates_log;
DELETE FROM messages WHERE peer_channel_id IS NOT NULL;
DROP INDEX messages_channel_idx;
ALTER TABLE messages
    DROP CONSTRAINT messages_peer_check,
    DROP COLUMN pinned,
    DROP COLUMN channel_msg_id,
    DROP COLUMN peer_channel_id,
    ADD CONSTRAINT messages_peer_check CHECK ((peer_user_id IS NULL) <> (peer_chat_id IS NULL));
DROP TABLE channel_members;
DROP TABLE channels;
