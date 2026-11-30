// Package chat is the Core API module for in-app conversations between a
// customer and a driver about a booking (docs/specs/shared/chat.md). Trips opens
// a booking's conversation when the booking is confirmed and says when the
// booking ended; the conversation closes 24 hours later and becomes read-only.
//
// Database: chat schema (conversations, conversation_participants, messages).
// The Realtime service delivers live messages and may only insert messages and
// update read receipts; everything else is owned here.
//
// HTTP: /v1/me/conversations/* (both modes; only participants see a conversation).
package chat
