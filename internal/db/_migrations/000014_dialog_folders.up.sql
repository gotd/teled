-- dialog_folders keeps the folder of an account's dialog that is not in the
-- main list (folder 0); today that is only the archive (folder 1).
CREATE TABLE dialog_folders
(
    user_id      BIGINT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    peer_user_id BIGINT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    folder_id    INT    NOT NULL,
    PRIMARY KEY (user_id, peer_user_id)
);
