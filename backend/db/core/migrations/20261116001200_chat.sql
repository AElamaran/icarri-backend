-- core database · chat module

-- =============================================================================
-- chat — customer ↔ driver messages for a booking or ride request.
-- Phone numbers are never shown; message text is filtered for numbers.
-- =============================================================================

CREATE TABLE chat.conversations (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    context_type         text        NOT NULL,
    context_id           uuid        NOT NULL,                    -- ref: trips.bookings or dispatch.ride_requests
    status               text        NOT NULL DEFAULT 'OPEN',
    closes_at            timestamptz,                             -- trip end + 24 h, then read-only
    closed_at            timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT conversations_context_chk CHECK (context_type IN ('BOOKING', 'RIDE_REQUEST')),
    CONSTRAINT conversations_status_chk CHECK (status IN ('OPEN', 'CLOSED')),
    CONSTRAINT conversations_context_key UNIQUE (context_type, context_id)
);
COMMENT ON TABLE chat.conversations IS 'One conversation per booking or ride request. Closes after the trip so contact does not continue off-platform.';
CREATE INDEX conversations_closing_idx ON chat.conversations (closes_at) WHERE status = 'OPEN';   -- job: close chats 24 h after the trip

CREATE TABLE chat.conversation_participants (
    conversation_id      uuid        NOT NULL REFERENCES chat.conversations (id),
    user_id              uuid        NOT NULL,                    -- ref: identity.users
    participant_role     text        NOT NULL,
    last_read_message_id bigint,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- joined at
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    PRIMARY KEY (conversation_id, user_id),
    CONSTRAINT conversation_participants_role_chk CHECK (participant_role IN ('CUSTOMER', 'DRIVER', 'SUPPORT'))
);
COMMENT ON TABLE chat.conversation_participants IS 'Who is in a conversation and how far they have read (unread badge).';
CREATE INDEX conversation_participants_user_idx ON chat.conversation_participants (user_id);

CREATE TABLE chat.messages (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    conversation_id      uuid        NOT NULL REFERENCES chat.conversations (id),
    sender_user_id       uuid,                                    -- null for SYSTEM messages
    kind                 text        NOT NULL DEFAULT 'TEXT',
    body                 text        NOT NULL,
    client_message_id    uuid        NOT NULL,                    -- dedupe when the app resends on a bad network
    redacted_at          timestamptz,
    redacted_by_user_id  uuid,                                    -- ref: identity.users (moderator)
    redaction_reason     text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT messages_sender_fkey FOREIGN KEY (conversation_id, sender_user_id) REFERENCES chat.conversation_participants (conversation_id, user_id),
    CONSTRAINT messages_kind_chk CHECK (kind IN ('TEXT', 'SYSTEM', 'LOCATION')),
    CONSTRAINT messages_sender_chk CHECK ((kind = 'SYSTEM') = (sender_user_id IS NULL)),
    CONSTRAINT messages_body_chk CHECK (length(body) BETWEEN 1 AND 2000),
    CONSTRAINT messages_client_id_key UNIQUE (conversation_id, client_message_id)
);
COMMENT ON TABLE chat.messages IS 'Chat messages. The composite FK guarantees only a participant can post into a conversation. Kept 180 days.';
CREATE INDEX messages_conversation_idx ON chat.messages (conversation_id, id DESC);

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON chat.conversations FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON chat.conversation_participants FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
