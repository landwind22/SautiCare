# How to add a database migration

**Type:** How-to (Diátaxis) · **ADR:** [ADR-0010](../adr/ADR-0010-forward-only-migrator.md) · **Runbook:** [database-migrations](../runbooks/database-migrations.md)

1. Create the next file in the store's directory, for example `db/operational/migrations/<NNNN>_short_name.sql`, using lower-case snake case. **Never edit a file that has already been merged:** applied migrations are checksummed and the migrator refuses to run if one changes.
2. Write forward-only SQL:
   - Grant least privilege explicitly, and `REVOKE … FROM PUBLIC` for new functions.
   - Give every `SECURITY DEFINER` function `SET search_path = <schema>, pg_temp`.
   - Set timestamps with `clock_timestamp()`, and keep them out of runtime roles' INSERT grants: grant INSERT on the data columns only.
   - A table whose runtime roles hold column-level INSERT (for example `op.ussd_steps` since 0027, and the analytic, linkage and media writer tables) gives a new column no INSERT privilege: grant it explicitly in the migration that adds the column.
   - Keep the file quick. It waits at most 3 seconds for each lock and is tried 4 times ([ADR-0035](../adr/ADR-0035-leader-liveness-and-shutdown.md)). No statement may run for longer than 1 minute: a file that needs more sets its own limit first, with `SET LOCAL statement_timeout = '…';`, and says why in a comment.
3. If the statement uses PostgreSQL 18 syntax that sqlc v1.31.1 cannot parse (`WITHOUT OVERLAPS`), put it inside `DO $$ BEGIN EXECUTE '…'; END $$;` with a comment pointing at ADR-0011.
4. Add or adjust queries in `db/<store>/queries/`, then run `scripts/tools/install-sqlc.sh && bin/sqlc generate` and commit the generated code.
5. Write the integration test first, then run it: `go test -tags integration ./internal/platform/pg/...`.
6. For `db/analytic/`: the PI must approve the pull request (CODEOWNERS, not enforced, by the owner's decision O-1 in the evaluation audit), and during the study window an amendment record is required.
7. Update `docs/reference/stores.md`: list each new table, and write the new privileges in the row of the role. `TestThePrivilegePageIsTrue` checks that the page names each operational table, and each table and function that a role can use.
8. For a new operational table, say in `internal/platform/pg/opstore/audit_integration_test.go` how its changes reach the audit ledger, or why they do not (`inLedger`). `TestEveryTableReachesTheLedgerOrSaysWhyNot` fails until you do ([ADR-0072](../adr/ADR-0072-who-did-what-is-in-the-ledger.md)). A log refuses every change with the triggers of `op.append_only()` ([ADR-0071](../adr/ADR-0071-no-record-goes-missing-unseen.md)).
9. Add every new table and column to `governance/record-categories.yaml`. A table absent from `governance/record-categories.baseline.yaml` needs `dpo_status: approved`. CI fails when a migration adds a table or column the register does not list (T-012).
10. Add the migration to [design changes](../reference/design-changes.md), with its pull request and its decision.
