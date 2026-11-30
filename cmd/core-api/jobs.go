package main

import (
	"context"
	"time"

	"github.com/icarri/icarri-backend/internal/chat"
	"github.com/icarri/icarri-backend/internal/dispatch"
	"github.com/icarri/icarri-backend/internal/identity"
	"github.com/icarri/icarri-backend/internal/platform/jobs"
	"github.com/icarri/icarri-backend/internal/platform/outbox"
)

// coreJobs lists the Core API's background jobs (docs/specs/shared/background-jobs.md, ADR 0008).
// The end-to-end tests run the same list on in-memory stores.
func coreJobs(relay *outbox.Relay, identityMod *identity.Module, dispatchMod *dispatch.Module, chatMod *chat.Module,
	purge func(ctx context.Context) error) []jobs.Job {
	return []jobs.Job{
		{Name: "identity.anonymise", Every: 10 * time.Minute, Run: identityMod.AnonymiseDue},
		{Name: "outbox.relay", Every: 2 * time.Second, Run: relay.Run},
		{Name: "dispatch.sweep", Every: 5 * time.Second, Run: dispatchMod.Sweep},
		{Name: "chat.close", Every: time.Minute, Run: chatMod.CloseDue},
		{Name: "platform.purge", Every: time.Hour, Run: purge},
	}
}
