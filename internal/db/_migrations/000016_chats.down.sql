ALTER TABLE drafts
    RENAME COLUMN peer TO peer_user_id;
DELETE FROM dialog_folders WHERE peer < 0;
ALTER TABLE dialog_folders
    RENAME COLUMN peer TO peer_user_id;
ALTER TABLE dialog_folders
    ADD CONSTRAINT dialog_folders_peer_user_id_fkey FOREIGN KEY (peer_user_id) REFERENCES users (id) ON DELETE CASCADE;
DELETE FROM messages WHERE peer_chat_id IS NOT NULL;
ALTER TABLE messages
    DROP CONSTRAINT messages_peer_check,
    DROP COLUMN action,
    DROP COLUMN peer_chat_id,
    ALTER COLUMN peer_user_id SET NOT NULL;
DROP TABLE chat_members;
DROP TABLE chats;
