# Feature specs

Every feature starts here ([ADR 0006](../adr/0006-contract-first-and-spec-driven-development.md)).
A spec is short, precise and reviewed **before** the contract and code. Backend, web and mobile all
build from the same spec, and Claude Code reads it instead of exploring the whole code base.

## The flow

```
1. Spec      docs/specs/<area>/<feature>.md     what and why; acceptance criteria with ids
2. Contract  contracts/openapi/*.yaml           exact endpoints, requests, responses, errors
3. Tests     *_test.go named after criterion ids e.g. TestBooking_BOOK03_HoldExpires
4. Code      until the tests pass
```

Each stage is a pull request (stages 1 and 2 can share one). Every later PR links its spec.

## Rules

- Use [TEMPLATE.md](TEMPLATE.md). Keep a spec to what one person can review in 15 minutes; split bigger features.
- **Acceptance criteria are numbered** with the feature prefix (`BOOK-01`, `BOOK-02`, ...). Never
  renumber; retire an id instead of reusing it.
- Each criterion is testable: given / when / then, with concrete values.
- Name the prototype screen each part comes from, so the apps match it.
- Open questions are listed, not guessed. A spec with open questions is not ready for code.

## Index

Start with the **[Phase 1 map](phase-1-map.md)**: every prototype screen element → endpoint, the
decisions taken from the prototype, and the open questions.

| Prefix | Spec | Area | Status |
|---|---|---|---|
| AUTH | [Sign-in](shared/sign-in.md) | shared | Built |
| PROF | [Profile, addresses, emergency contacts, account](shared/profile.md) | shared | Built (anonymising: next) |
| HOME | [Home screens and recent activity](shared/home-and-activity.md) | shared | Built |
| BOOK | [Find a ride and book a seat](customer/find-and-book.md) | customer | Built |
| REQ | [On-demand ride requests](customer/ride-request.md) | customer + driver | Built |
| TRIP | [Driver goes online, posts and runs trips](driver/post-and-run-trips.md) | driver | Built in part |
| ONB | [Driver onboarding and vehicles](driver/onboarding-and-vehicles.md) | driver | Built |
| PAY | [Wallet, paying for rides, earnings and payouts](shared/wallet-and-earnings.md) | shared | Built (weekly payouts: next) |
| CHAT | [Messages between customer and driver](shared/chat.md) | shared | Built |
| ADM | [Admin portal operations](admin/operations.md) | admin | Built |
| JOBS | [Background jobs](shared/background-jobs.md) | platform | Built in part |
