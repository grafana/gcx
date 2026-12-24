# Concepts

## Errors and events

An *event* is one occurrence an SDK sent. Events with the same fingerprint form one *error*, so a changed message or line number keeps an error together. An SDK `fingerprint` replaces the grouping.

Payloads are scrubbed and cut. `[Filtered]` stands for a secret, `[email]` for an email address, `[ip]` for an IP address and `[card]` for a card number. `…` marks where something was cut. A marker is not the real value; never report it as what the app held. Scrubbing is best effort, so don't copy breadcrumbs or frame variables into a PR, issue or comment.

## Statuses

An error is *open*, *regressed*, *resolved* or *ignored*.

| From | Can go to |
|------|-----------|
| open | resolved, ignored |
| regressed | resolved, ignored |
| resolved | open (a person reopens it), regressed (an event from another release) |
| ignored | open, resolved |

Resolving means "fixed in the next release". Events from the release it was resolved under keep it resolved; an event from another release brings it back as *regressed*. Without a release on events, nothing can regress. Only a resolved error regresses, and a regressed error can't be reopened: resolve or ignore it.

*New* is a label, not a status: an open error first seen in the last 7 days that nobody reviewed. The time range never changes which errors are *New*, and a regressed error never carries it. `errors list --status new` lists them. Marking an error reviewed removes *New* for everyone and keeps it open.

## Snoozes

An ignore without a condition lasts until a person reopens or resolves it. With conditions it is a *snooze*: the first one met reopens the error as *open*.

| Flag | Met when |
|------|----------|
| `--until` | The time has passed |
| `--more-events` | That many further events arrived |
| `--rate-events` with `--rate-window` | That many events fell inside the window |
| `--more-users` | About that many more users were affected |

Ignoring an ignored error replaces every condition and restarts the counts. An ignored error never regresses. `errors activity list --type status-change` says which condition reopened it.

## Users

Affected-user counts are estimates of distinct `user.id` values on events. Never add the counts of two errors or two time ranges; the same user can be in both.

## Lag

Counts, timelines, releases and custom fields lag ingest by a minute or two. A new error and a status change show at once. When a count looks short right after events arrive, read `errors events list` or wait and retry.

Times are RFC 3339 in UTC.
