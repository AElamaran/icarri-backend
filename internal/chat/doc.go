// Package chat is the Core API module for in-app conversations between a
// customer and a driver about a booking. It creates conversations, adds
// participants and serves message history.
//
// Database: chat schema (conversations, conversation_participants, messages).
// The Realtime service delivers live messages and may only insert messages and
// update read receipts; everything else is owned here.
//
// HTTP: /v1/customer/conversations/* and /v1/driver/conversations/*.
package chat
