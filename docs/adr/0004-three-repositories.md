# 0004. Three repositories: backend, web, mobile

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

A separate developer builds the mobile app. The backend and web teams work alongside, and each
team needs ownership, its own CI and its own review flow, while all three must agree on the API.

## Decision

| Repository | Holds |
|---|---|
| **icarri-backend** | Core API and Payments (later Notifications, Realtime), both databases, `contracts/` (the API source of truth), specs and design docs |
| **icarri-web** | User web app and admin portal (pnpm + Turborepo), shared UI, i18n, generated API client |
| **icarri-mobile** | The Expo app, with its own generated API client |

The web and mobile repositories generate their API clients from icarri-backend `contracts/openapi`.
A contract change is a pull request in icarri-backend that names the affected apps.

## Consequences

- Each team owns its repository, history and CI; the mobile developer sees only mobile code.
- Every service and app still runs, builds and deploys on its own, whatever the repository layout.
- Splitting further later keeps history (`git filter-repo`); Core API and Payments share only
  `internal/platform`, which would become a small shared module.

## Alternatives considered

- **One repository for everything:** simplest for one team, but mixes ownership and access.
- **One repository per app or service (five or more):** maximum isolation, but shared code and
  contracts would be published and synchronised five ways, and one feature would need several pull requests.
