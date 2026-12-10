-- polls holds the poll of a message: its definition (teled.Poll as JSON)
-- and whether it is closed.
CREATE TABLE polls
(
    global_id BIGINT PRIMARY KEY REFERENCES messages (global_id) ON DELETE CASCADE,
    poll      JSONB   NOT NULL,
    closed    BOOLEAN NOT NULL DEFAULT FALSE
);

-- poll_votes holds each voter's answers, one row per answer.
CREATE TABLE poll_votes
(
    global_id BIGINT      NOT NULL REFERENCES polls (global_id) ON DELETE CASCADE,
    user_id   BIGINT      NOT NULL,
    option    INT         NOT NULL,
    date      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (global_id, user_id, option)
);
