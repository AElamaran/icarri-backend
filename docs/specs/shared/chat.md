# CHAT: Messages between customer and driver

- **Status:** Ready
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
- The conversation closes 24 hours after the trip ends, then becomes read-only.
- Until the Realtime service exists, apps poll every 10 seconds while the chat is open; the
  `after_id` parameter returns only newer messages, so polling stays cheap.
- Each conversation item shows the other person's display name, the booking it belongs to, the last
  message and the unread count.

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
