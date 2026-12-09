# Schema (v1: Foundation + DMs)

Status: Draft
Date: 2026-06-11

Proposed PostgreSQL schema for the v1 scope. This is the design target for the
migrations under `internal/db/_migrations`; the authoritative, implemented schema
will live in `internal/db/SCHEMA.md` (kept in sync with migrations, per the
lilith convention). River manages its own tables via its own migrations.

Conventions: `BIGINT` ids, `TIMESTAMPTZ` dates, squirrel dollar placeholders,
upserts via `ON CONFLICT`. A conversation is named by a peer key: the user id
for a private chat, the negated chat id for a basic group, and
`-1000000000000 - id` for a channel (as in the Bot API).
Dialog folders, drafts and the update log use peer keys.

## auth_keys

MTProto auth keys, backing `AuthKeyStore`. Looked up by `key_id` on every
connection (custom server, no tgtest) so clients reconnect without re-running key
exchange after a restart. See
[architecture](architecture.md#auth-keys-and-sessions).

| Column      | Type        | Constraints           |
|-------------|-------------|-----------------------|
| key_id      | BYTEA       | PRIMARY KEY (8 bytes) |
| auth_key    | BYTEA       | NOT NULL (256 bytes)  |
| dc_id       | INT         | NOT NULL              |
| is_perm     | BOOLEAN     | NOT NULL DEFAULT TRUE |
| created_at  | TIMESTAMPTZ | NOT NULL DEFAULT now()|
| expires_at  | TIMESTAMPTZ |                       |

## sessions

MTProto session ↔ logged-in user binding.

| Column      | Type        | Constraints                                  |
|-------------|-------------|----------------------------------------------|
| session_id  | BIGINT      | PRIMARY KEY                                  |
| key_id      | BYTEA       | NOT NULL, FK → auth_keys(key_id)             |
| user_id     | BIGINT      | FK → users(id) (null until signed in)        |
| layer       | INT         | NOT NULL DEFAULT 0                            |
| device      | TEXT        | NOT NULL DEFAULT ''                           |
| created_at  | TIMESTAMPTZ | NOT NULL DEFAULT now()                        |
| last_seen   | TIMESTAMPTZ | NOT NULL DEFAULT now()                        |

## users

| Column      | Type        | Constraints                          |
|-------------|-------------|--------------------------------------|
| id          | BIGSERIAL   | PRIMARY KEY                          |
| access_hash | BIGINT      | NOT NULL                             |
| phone       | TEXT        | UNIQUE                               |
| username    | TEXT        | UNIQUE                               |
| first_name  | TEXT        | NOT NULL DEFAULT ''                  |
| last_name   | TEXT        | NOT NULL DEFAULT ''                  |
| about       | TEXT        | NOT NULL DEFAULT ''                  |
| is_bot      | BOOLEAN     | NOT NULL DEFAULT FALSE               |
| bot_token   | TEXT        | UNIQUE (set for bot accounts)        |
| bot_owner_id | BIGINT     | FK → users(id) (creator, for BotFather bots) |
| photo_file_id | BIGINT    | FK → files(id)                       |
| created_at  | TIMESTAMPTZ | NOT NULL DEFAULT now()               |

Bots log in with `auth.importBotAuthorization`: the first login with a
well-formed `<id>:<secret>` token auto-provisions a `is_bot` account holding
that `bot_token`, and later logins reuse it.

BotFather (a built-in bot seeded with the fixed id `93372553`) mints tokens
interactively: DMs to it are answered inline by the server, and the `/newbot`
flow creates a `bot_owner_id`-owned bot and returns its token.

## botfather_sessions

A user's position in a multi-step BotFather flow (e.g. `/newbot` asks for a
name, then a username). The row is cleared when the flow completes or is
canceled.

| Column     | Type   | Constraints                                    |
|------------|--------|------------------------------------------------|
| user_id    | BIGINT | PRIMARY KEY, FK → users(id) ON DELETE CASCADE  |
| step       | TEXT   | NOT NULL (e.g. `newbot_name`, `newbot_username`)|
| draft_name | TEXT   | NOT NULL DEFAULT '' (pending bot name)         |

## bot_commands

A bot's published command list, per scope and language. `scope` is the
hex-encoded MTProto `BotCommandScope` so every scope variant (including
peer-specific ones) maps to a distinct row.

| Column      | Type    | Constraints                                      |
|-------------|---------|--------------------------------------------------|
| bot_user_id | BIGINT  | NOT NULL, PK, FK → users(id) ON DELETE CASCADE   |
| scope       | TEXT    | NOT NULL, PK                                     |
| lang_code   | TEXT    | NOT NULL DEFAULT '', PK                          |
| commands    | JSONB   | NOT NULL DEFAULT '[]' ([{command, description}]) |

Managed by `bots.setBotCommands` / `bots.getBotCommands` /
`bots.resetBotCommands`.

## phone_codes

Login code issuance (no real SMS; code handed to a `CodeSink`).

| Column      | Type        | Constraints                          |
|-------------|-------------|--------------------------------------|
| phone       | TEXT        | NOT NULL                             |
| code_hash   | TEXT        | NOT NULL                             |
| code        | TEXT        | NOT NULL                             |
| attempts    | INT         | NOT NULL DEFAULT 0                   |
| created_at  | TIMESTAMPTZ | NOT NULL DEFAULT now()               |
| expires_at  | TIMESTAMPTZ | NOT NULL                             |

PK `(phone, code_hash)`. Expired rows pruned by a River periodic job.

## contacts

Per-account address book.

| Column          | Type    | Constraints                              |
|-----------------|---------|------------------------------------------|
| owner_user_id   | BIGINT  | NOT NULL, PK, FK → users(id) ON DELETE CASCADE |
| contact_user_id | BIGINT  | NOT NULL, PK, FK → users(id)             |
| first_name      | TEXT    | NOT NULL DEFAULT ''                      |
| last_name       | TEXT    | NOT NULL DEFAULT ''                      |

## chats

Basic groups (`messages.createChat`). Members, the creator included, are in
`chat_members`. The creator, or whoever invited a member, may remove that
member; anyone may leave. Every change of the member list bumps `version`.

| Column     | Type        | Constraints              |
|------------|-------------|--------------------------|
| id         | BIGSERIAL   | PRIMARY KEY              |
| title      | TEXT        | NOT NULL                 |
| creator_id | BIGINT      | NOT NULL, FK → users(id) |
| date       | TIMESTAMPTZ | NOT NULL DEFAULT now()   |
| version    | INT         | NOT NULL DEFAULT 1       |

## chat_members

| Column     | Type        | Constraints                                    |
|------------|-------------|------------------------------------------------|
| chat_id    | BIGINT      | NOT NULL, PK, FK → chats(id) ON DELETE CASCADE |
| user_id    | BIGINT      | NOT NULL, PK, FK → users(id) ON DELETE CASCADE |
| inviter_id | BIGINT      | NOT NULL, FK → users(id)                       |
| date       | TIMESTAMPTZ | NOT NULL DEFAULT now()                         |

A message to a group gets a `message_refs` row for each current member, so a
member sees the history from the moment they joined, and a member who left
keeps what they got until then. Joining, leaving and renaming are service
messages (`action`).

## channels

Broadcast channels and supergroups (`megagroup`). Unlike a basic group, a
channel's messages are not copied to the members: a message is a `messages`
row with `peer_channel_id` and its id in the channel (`channel_msg_id`), and
the channel has one `pts` sequence for everyone, logged in
`channel_updates_log` and replayed by `updates.getChannelDifference`. A
channel with a `username` is public: anyone may read and join it.

| Column         | Type        | Constraints                                   |
|----------------|-------------|-----------------------------------------------|
| id             | BIGSERIAL   | PRIMARY KEY                                   |
| access_hash    | BIGINT      | NOT NULL (one for all users)                  |
| title          | TEXT        | NOT NULL                                      |
| about          | TEXT        | NOT NULL DEFAULT ''                           |
| username       | TEXT        | unique case-insensitively; NULL: private      |
| megagroup      | BOOLEAN     | NOT NULL                                      |
| forum          | BOOLEAN     | NOT NULL DEFAULT FALSE (split into topics)    |
| linked_chat_id | BIGINT      | FK → channels(id); the discussion group / its channel |
| creator_id     | BIGINT      | NOT NULL, FK → users(id)                      |
| date           | TIMESTAMPTZ | NOT NULL DEFAULT now()                        |
| pts            | INT         | NOT NULL DEFAULT 0                            |
| top_message_id | BIGINT      | NOT NULL DEFAULT 0 (the last id given out)    |

## channel_members

Members with their role (`creator`, `admin`, `member`) and read state. A new
member has read everything sent before they joined. Anyone posts in a
supergroup; only the creator and admins post in a broadcast channel, and
their posts are signed by the channel.

| Column             | Type        | Constraints                                       |
|--------------------|-------------|---------------------------------------------------|
| channel_id         | BIGINT      | NOT NULL, PK, FK → channels(id) ON DELETE CASCADE |
| user_id            | BIGINT      | NOT NULL, PK, FK → users(id) ON DELETE CASCADE    |
| inviter_id         | BIGINT      | NOT NULL                                          |
| role               | TEXT        | NOT NULL                                          |
| date               | TIMESTAMPTZ | NOT NULL DEFAULT clock_timestamp()                |
| read_inbox_max_id  | BIGINT      | NOT NULL DEFAULT 0                                |
| read_outbox_max_id | BIGINT      | NOT NULL DEFAULT 0 (own messages read by others)  |

## channel_topics

The topics of a forum: a supergroup turned into one by
`channels.toggleForum`, which also creates the General topic (id 1). A topic
starts with its `topicCreate` service message, and the topic's id is that
message's id. A message goes to the topic named by `top_msg_id`, or to the
topic of the message it replies to, or to General; `messages.getReplies`
lists a topic's messages. Members post to an open topic; a closed one takes
messages from admins and its creator, who also rename and close it.

| Column     | Type        | Constraints                                       |
|------------|-------------|---------------------------------------------------|
| channel_id | BIGINT      | NOT NULL, PK, FK → channels(id) ON DELETE CASCADE |
| id         | BIGINT      | NOT NULL, PK (the topicCreate message id)         |
| title      | TEXT        | NOT NULL                                          |
| icon_color | INT         | NOT NULL DEFAULT 0                                |
| creator_id | BIGINT      | NOT NULL                                          |
| date       | TIMESTAMPTZ | NOT NULL DEFAULT clock_timestamp()                |
| closed     | BOOLEAN     | NOT NULL DEFAULT FALSE                            |

## Discussion groups and reply threads

`channels.setDiscussionGroup` links a broadcast channel with a supergroup,
both ways (`linked_chat_id`). Each new post of the channel is copied to the
group, sent by the channel (`fwd_from_channel_id`, `fwd_channel_post`); the
copy starts the post's comment thread. Outside a forum, a reply in a
supergroup joins the thread of the message it replies to, and `topic_id` is
the thread's first message. `messages.getDiscussionMessage`, `getReplies` and
`readDiscussion` take a post and work on its thread in the group; a post
carries `replies` (count, newest comment, the reader's read state).

## channel_topic_reads

A member's read state of a forum topic or a reply thread, set by
`messages.readDiscussion` and by posting to a topic. A member has read a message of a topic when its id is at
most the greater of the topic's and the channel's `read_inbox_max_id`, so
`channels.readHistory` reads every topic. A forum dialog's unread count is the
sum over its topics.

| Column             | Type   | Constraints                                                     |
|--------------------|--------|-----------------------------------------------------------------|
| channel_id         | BIGINT | NOT NULL, PK, FK → channels(id) ON DELETE CASCADE               |
| topic_id           | BIGINT | NOT NULL, PK (a topic or a thread's first message)              |
| user_id            | BIGINT | NOT NULL, PK, FK → users(id) ON DELETE CASCADE                  |
| read_inbox_max_id  | BIGINT | NOT NULL DEFAULT 0                                              |
| read_outbox_max_id | BIGINT | NOT NULL DEFAULT 0 (own messages of the topic read by others)   |

## channel_updates_log

| Column     | Type        | Constraints                                       |
|------------|-------------|---------------------------------------------------|
| channel_id | BIGINT      | NOT NULL, PK, FK → channels(id) ON DELETE CASCADE |
| pts        | INT         | NOT NULL, PK                                      |
| pts_count  | INT         | NOT NULL                                          |
| type       | TEXT        | NOT NULL (new, edit, delete, pin)                 |
| global_id  | BIGINT      |                                                   |
| extra      | JSONB       | the message ids; for pin, the state too           |
| date       | TIMESTAMPTZ | NOT NULL DEFAULT now()                            |

## dialogs

Not a table: an account's dialog list (top message, read state, unread count)
is computed from `message_refs`. Drafts live in `drafts`, and the folder of a
dialog in `dialog_folders`.

## dialog_folders

The folder of an account's dialog when it is not in the main list (folder 0).
Telegram has one other folder, the archive (folder 1). Set by
`folders.editPeerFolders`; an incoming message deletes the recipient's row,
bringing the chat back to the main list, and logs that move.

| Column       | Type   | Constraints                                    |
|--------------|--------|------------------------------------------------|
| user_id      | BIGINT | NOT NULL, PK, FK → users(id) ON DELETE CASCADE |
| peer         | BIGINT | NOT NULL, PK (peer key)                        |
| folder_id    | INT    | NOT NULL (1: archive)                          |

## messages

Canonical message content (one row per logical message, shared by both
participants of a DM or the members of a group, or posted to a channel).
Exactly one of `peer_user_id`, `peer_chat_id` and `peer_channel_id` is set.

| Column             | Type        | Constraints                                  |
|--------------------|-------------|----------------------------------------------|
| global_id          | BIGSERIAL   | PRIMARY KEY                                  |
| from_user_id       | BIGINT      | NOT NULL, FK → users(id)                     |
| peer_user_id       | BIGINT      | FK → users(id); NULL in a group              |
| peer_chat_id       | BIGINT      | FK → chats(id); NULL in a private chat       |
| text               | TEXT        | NOT NULL DEFAULT ''                          |
| date               | TIMESTAMPTZ | NOT NULL DEFAULT now()                       |
| edit_date          | TIMESTAMPTZ |                                              |
| reply_to_global_id | BIGINT      | FK → messages(global_id) ON DELETE SET NULL  |
| random_id          | BIGINT      | NOT NULL DEFAULT 0                           |
| deleted            | BOOLEAN     | NOT NULL DEFAULT FALSE                       |
| media_file_id      | BIGINT      | FK → files(id) ON DELETE SET NULL            |
| entities           | BYTEA       | TL-encoded sender entities; NULL: detect     |
| fwd_from_user_id   | BIGINT      | FK → users(id) ON DELETE SET NULL            |
| fwd_date           | TIMESTAMPTZ | original date of a forwarded message         |
| reply_markup       | BYTEA       | TL-encoded bot keyboard; NULL: none          |
| action             | BYTEA       | TL-encoded service action; NULL: a message   |
| peer_channel_id    | BIGINT      | FK → channels(id); NULL outside channels     |
| channel_msg_id     | BIGINT      | id in the channel, unique per channel        |
| pinned             | BOOLEAN     | pinned in the channel                        |
| topic_id           | BIGINT      | forum topic or thread; NULL: General / none  |
| fwd_from_channel_id| BIGINT      | the channel of a post copied to its group    |
| fwd_channel_post   | BIGINT      | the id of that post in the channel           |

Only bots attach `reply_markup`; Telegram ignores it from users. An edit
replaces the keyboard, and an edit without one drops it. Callback buttons
are pressed with `messages.getBotCallbackAnswer`: the bot gets
`updateBotCallbackQuery` and answers with `messages.setBotCallbackAnswer`
within 10 seconds, or the caller gets `BOT_RESPONSE_TIMEOUT`. Pending
queries live only in memory.

## message_refs

Per-account view of a message: Telegram message ids are **per-account** local
sequences, so each participant references the canonical message under their own
`message_id`.

| Column        | Type    | Constraints                                  |
|---------------|---------|----------------------------------------------|
| user_id       | BIGINT  | NOT NULL, PK, FK → users(id) ON DELETE CASCADE |
| message_id    | BIGINT  | NOT NULL, PK (per-account local id)          |
| global_id     | BIGINT  | NOT NULL, FK → messages(id) ON DELETE CASCADE |
| out           | BOOLEAN | NOT NULL (true if the user is the sender)    |
| unread        | BOOLEAN | NOT NULL DEFAULT TRUE                        |
| pinned        | BOOLEAN | NOT NULL DEFAULT FALSE (pinned in this user's view) |

Index `message_refs_user_idx` on `(user_id, message_id)`. The per-account
`message_id` is allocated from a per-user counter (next id = current max + 1),
inside the send transaction.

`pinned` is per participant: `messages.updatePinnedMessage` sets it on both
refs, or only on the caller's with `pm_oneside`.

## message_reactions

Reactions to a message, shared by both participants of a DM: one per user,
a new one replaces the old (`messages.sendReaction`).

| Column    | Type        | Constraints                                       |
|-----------|-------------|---------------------------------------------------|
| global_id | BIGINT      | NOT NULL, PK, FK → messages(global_id) ON DELETE CASCADE |
| user_id   | BIGINT      | NOT NULL, PK, FK → users(id) ON DELETE CASCADE    |
| reaction  | TEXT        | NOT NULL (the emoji)                              |
| date      | TIMESTAMPTZ | NOT NULL DEFAULT now()                            |

Reaction changes carry no pts, as in Telegram, so they are not in
`updates_log`.

## polls

The poll of a message, sent with `messages.sendMedia` (`inputMediaPoll`) and
closed by its author with `messages.editMessage`. The poll id is the
message's `global_id`; an answer's option is its index as a decimal string.

| Column    | Type    | Constraints                                              |
|-----------|---------|----------------------------------------------------------|
| global_id | BIGINT  | PK, FK → messages(global_id) ON DELETE CASCADE           |
| poll      | JSONB   | NOT NULL (question, answers, flags, quiz answer, solution) |
| closed    | BOOLEAN | NOT NULL DEFAULT FALSE                                   |

## poll_votes

One row per answer a user chose (`messages.sendVote`, which replaces them).
Votes push `updateMessagePoll` to everyone with the message; like
reactions, they carry no pts.

| Column    | Type        | Constraints                                        |
|-----------|-------------|----------------------------------------------------|
| global_id | BIGINT      | NOT NULL, PK, FK → polls(global_id) ON DELETE CASCADE |
| user_id   | BIGINT      | NOT NULL, PK                                       |
| option    | INT         | NOT NULL, PK (the answer's index)                  |
| date      | TIMESTAMPTZ | NOT NULL DEFAULT now()                             |

## files

Media metadata. Blob bytes live in the `ObjectStore` under `object_key`.

| Column        | Type        | Constraints                          |
|---------------|-------------|--------------------------------------|
| id            | BIGSERIAL   | PRIMARY KEY                          |
| owner_user_id | BIGINT      | NOT NULL, FK → users(id)             |
| object_key    | TEXT        | NOT NULL (content-addressed key)     |
| size          | BIGINT      | NOT NULL                             |
| mime          | TEXT        | NOT NULL DEFAULT ''                  |
| name          | TEXT        | NOT NULL DEFAULT ''                  |
| sha256        | BYTEA       | NOT NULL                             |
| file_reference| BYTEA       | NOT NULL                             |
| kind          | TEXT        | NOT NULL DEFAULT 'document'          |
| created_at    | TIMESTAMPTZ | NOT NULL DEFAULT now()               |

Index on `sha256` for dedup. `kind` ∈ {photo, document}.

## upload_parts

Crash-safe staging for multipart uploads (alternative to a temp dir).

| Column      | Type    | Constraints                          |
|-------------|---------|--------------------------------------|
| file_id     | BIGINT  | NOT NULL, PK (client-chosen)         |
| part_id     | INT     | NOT NULL, PK                         |
| bytes       | BYTEA   | NOT NULL                             |
| total_parts | INT     | NOT NULL DEFAULT 0                   |
| created_at  | TIMESTAMPTZ | NOT NULL DEFAULT now()           |

Cleared on finalize; stale rows GC'd by a River periodic job.

## update_state

Current per-account update sequence.

| Column      | Type        | Constraints                          |
|-------------|-------------|--------------------------------------|
| user_id     | BIGINT      | PRIMARY KEY, FK → users(id) ON DELETE CASCADE |
| pts         | BIGINT      | NOT NULL DEFAULT 0                   |
| qts         | BIGINT      | NOT NULL DEFAULT 0  (reserved)       |
| seq         | BIGINT      | NOT NULL DEFAULT 0                   |
| date        | TIMESTAMPTZ | NOT NULL DEFAULT now()               |

`pts` is allocated by `SELECT ... FOR UPDATE` on this row inside the send
transaction (see [architecture](architecture.md#update-sequence)).

## updates_log

Durable per-account update log for `updates.getDifference`.

| Column      | Type        | Constraints                          |
|-------------|-------------|--------------------------------------|
| user_id     | BIGINT      | NOT NULL, PK, FK → users(id) ON DELETE CASCADE |
| pts         | BIGINT      | NOT NULL, PK                         |
| pts_count   | INT         | NOT NULL DEFAULT 1                   |
| type        | TEXT        | NOT NULL (new, edit, delete, readinbox, readoutbox, pin, folder) |
| payload     | JSONB       | NOT NULL (enough to rebuild the tg.Update) |
| date        | TIMESTAMPTZ | NOT NULL DEFAULT now()               |

Index `updates_log_user_pts_idx` on `(user_id, pts)`. Rows below a retention
horizon are pruned by a River periodic job; clients past the horizon get
`updates.differenceTooLong` and resync.

## Notes

- River creates and owns its tables (`river_job`, `river_leader`, ...) via its
  own migration set, run alongside ours at startup.
- Secret-chat `qts` is intentionally absent.
- Channels have no admin promotion, bans, invite links, photos, views or
  discussion groups yet. A forwarded channel post names the admin who wrote
  it rather than the channel.
- Comments need membership of the discussion group, and the comment count
  of a post is not pushed: clients see it when they fetch the post.
- Forum topics have no icons (emoji), pinning, hiding or deletion
  (`messages.deleteTopicHistory`) yet, and topic changes are not logged for
  `updates.getChannelDifference` beyond their service messages.
- Polls have no close dates, open answers, answer media, entities in the
  question or `messages.getPollVotes`; a forwarded poll starts afresh
  instead of sharing votes with the original.
- A delete removes the canonical message, so in a group it is gone for every
  member, whoever deleted it.
