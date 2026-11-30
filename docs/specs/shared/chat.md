# CHAT: Messages between customer and driver

- **Status:** Built
- **Area:** shared
- **Prototype screens:** chat (header icon, "Message" on Ride Tracking)
- **Modules:** chat

## Goal

The customer and driver of a booking can message each other about pickup details, without sharing
more than they need to.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | /v1/me/conversations | My conversations, newest first |
| GET | /v1/me/conversations/{conversationId}/messages | Messages, paged (newest first) |
| POST | /v1/me/conversations/{conversationId}/messages | Send a message |
| POST | /v1/me/conversations/{conversationId}/read | Mark read up to a message |

## Rules

- A conversation opens when a booking is confirmed, with the customer and the driver as participants.
- Messages: text, 1–2,000 characters, with a `client_message_id` (UUID) so a resend after a bad
  network never duplicates. Phone numbers, emails and links are allowed but logged for moderation.
- The conversation closes 24 hours after the trip ends, then becomes read-only. A booking that is
  cancelled (by the customer, the driver or staff) or marked no-show closes 24 hours after that
  instead. A passenger who paid on board (and so completed early) keeps chatting until the trip
  ends. `closes_at` shows the time; until the closing job runs, a conversation past it reads as
  `CLOSED`.
- Until the Realtime service exists, apps poll every 10 seconds while the chat is open; the
  `after_id` parameter returns only newer messages, so polling stays cheap.
- Each conversation item shows the other person's display name, the booking it belongs to, the last
  message and the unread count. Names follow bookings: the driver's display name, the customer's
  short name ("Ishan F.").
- Bookings and passengers carry `conversation_id`, so Ride Tracking opens the chat directly.
- A resend returns the stored message even after the chat closes. The same `client_message_id`
  with another text is 409 `conflict`. Text is trimmed; only spaces is 422.
- `before_id` and `after_id` together are 422. Marking read takes a message of this conversation
  (else 422) and never moves the read position back; `unread_count` counts others' messages after it.
- Messages with a phone number, email or link are logged for moderation by conversation and message
  id only; the text never reaches the logs.

## Acceptance criteria

- **CHAT-01** Given a confirmed booking, then both the customer and driver see its conversation.
- **CHAT-02** Given a message sent twice with the same `client_message_id`, then it is stored once and the same message is returned.
- **CHAT-03** Given a user who isn't a participant, when reading or sending, then 404 `not_found`.
- **CHAT-04** Given a conversation closed 24 hours after the trip, when sending, then 409 `invalid_state`; reading still works.
- **CHAT-05** Given `after_id`, then only messages with a higher id are returned.
- **CHAT-06** Given an empty or 2,001-character message, then 422 `validation_failed`.

## Data

`chat.conversations`, `conversation_participants`, `messages`. No schema change.

## Out of scope

Live delivery and typing indicators (Realtime service), images and location messages, moderation tools.
