-- pinned marks a message pinned in its owner's view of the conversation: a
-- one-sided pin leaves the other participant's ref untouched.
ALTER TABLE message_refs
    ADD COLUMN pinned BOOLEAN NOT NULL DEFAULT FALSE;
