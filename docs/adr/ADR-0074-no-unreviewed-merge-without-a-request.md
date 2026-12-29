---
status: accepted
date: 2026-12-29
decision-makers: Sauti engineering (repository owner)
consulted: ADR-0042; CodeRabbit's documentation of its commands
informed: Principal Investigator, Medical Director, Data Protection Officer
---
# ADR-0074: A change merges unreviewed only after somebody asked for its review

## Context and Problem Statement

[ADR-0042](ADR-0042-fail-closed-merge-gate.md) lets the merge gate merge a commit that CodeRabbit has not reviewed (owner decision O-2). The owner made that decision for the days when CodeRabbit's quota is spent. The gate took 30 minutes of silence as the sign of it.

In the repository that the project [moved to](../reference/design-changes.md#the-repository-moved-on-28-december-2026) on 28 December 2026, silence means something else. CodeRabbit starts no review by itself there, because the repository is public and has fewer than 10 stars. It waits until somebody asks. If nobody asks, every change passes unreviewed after 30 minutes, and no other reviewer reads it.

When may a change merge without CodeRabbit's review?

## Decision Outcome

The owner was asked on 29 December 2026 whether the gate should refuse a change if nobody asked CodeRabbit to review it, and decided: "Yes, refuse it".

If CodeRabbit has not reviewed the last commit, the gate now looks for a request. It refuses until one of the PR's comments meets all of these conditions:

- **It holds only the command:** `@coderabbitai review` or `@coderabbitai full review`. So a quote, a piece of code or a sentence that names the command does not count.
- **One of the repository's own people wrote it:** GitHub calls the author an owner, a member or a collaborator. Anybody can comment in a public repository, and CodeRabbit's documentation does not say whose requests it follows.
- **It came after the push.** The time of the push is GitHub's own, as in ADR-0042.
- **Nobody has edited it.** CodeRabbit may have read it before the edit.

CodeRabbit then has 30 minutes from the newest request. The gate reads the requests again just before it merges. After that, O-2 applies as before. The message that the merge commit records also says when the review was asked for.

This replaces condition 2 of owner decision O-2 in ADR-0042, which counted the 30 minutes from the push. The rest of ADR-0042 stands. A commit that CodeRabbit has reviewed needs no request.

## Considered Options

* **Refuse until somebody has asked** (chosen).
* **Let the gate post the request itself.** Rejected: the gate would then have to wait for the answer. It writes as little as it can, and the author can ask right after the push, while CI runs.
* **Refuse every commit without a review.** Rejected: it would undo O-2. CodeRabbit's plan includes one review an hour, so a spent quota would stop every merge.
* **Keep the rule in the merge guide only.** Rejected: nothing would notice when somebody forgets.

## Consequences

* Good: a forgotten request stops the merge, and the refusal says what to do.
* Bad: each push needs a new comment, because a request counts only for the commit that was pushed before it.
* Bad: closing and reopening a PR, or a comment in the few seconds before CI starts, can make a request look older than the push. The gate then refuses, and a new comment solves it.
* Neutral: a request shows that somebody asked. It does not show that CodeRabbit was able to answer.

## Confirmation

`governance/tests/test_mergegate.py::test_an_unreviewed_head_needs_a_request_for_its_review`, `::test_a_head_without_a_coderabbit_review_merges_only_when_clean_and_asked_for`, `::test_an_unreviewed_head_needs_its_age_read`.
