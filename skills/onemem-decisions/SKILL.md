---
name: onemem-decisions
description: Record, look up and replace decisions in OneMem. Use when the user chooses between options, asks why something was done this way, proposes something that may contradict an earlier decision, or changes their mind about one.
---

# Decisions in OneMem

A decision has a statement, a reason and the options that lost. It is `proposed` until
a person accepts it, and only accepted decisions reach later conversations.

## Before proposing a direction

`recall` with `kinds: ["decision"]` and the topic. This also returns items with status
`proposed`, which nobody accepted yet; treat those as open questions. If an accepted decision stands
against what you are about to do, say so with its reason, and let the user choose.

## Record one

Call `decide` when a choice was made that later work has to respect, not for every step:

- `statement`: what holds from now on. "Invoices are stored in PostgreSQL."
- `rationale`: why, including the constraint that settled it.
- `alternatives`: what was rejected.
- `scope`: the service or area it covers.

Set `confirm: true` only when the user has just made this choice. The host asks them,
and their answer accepts it. Otherwise leave it out: the decision stays proposed. Read
the `status` in the answer: a host that cannot ask the user stores a proposal too.

## Replace one

Recall the old decision, then call `decide` with its `event_id` as
`supersedes_event_id`. The old one stays in force until the new one is accepted. To
accept a proposal, do the same: restate it, name its `event_id`, and set
`confirm: true` after the user agreed.
