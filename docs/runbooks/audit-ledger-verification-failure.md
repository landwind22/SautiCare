# Runbook: Audit ledger verification failure

| Field | Value |
|---|---|
| Owner | Platform engineering on call, with the Data Protection Officer |
| Severity | SEV-1 (possible integrity breach) |
| Alert / trigger | `SautiAuditChainDiverged`; `SautiAuditCheckpointsStopped` (SEV-2 until its cause is known: start at [Checkpoints have stopped](#checkpoints-have-stopped)); `sautictl verify-ledger` or `sautictl verify-coverage` exits non-zero (nightly job, restore drill, or manual run) |
| Last reviewed: | 2026-12-30 |
| Last drilled | Not yet drilled (M0, development only) |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary

The hash-chained audit ledger (ADR-0005) no longer verifies: an entry's hash does not match its canonical encoding, the sequence has a gap, a checkpoint signature is invalid, or a checkpoint vouches for entries that are gone (truncation). Or the ledger verifies, but it and the operational store do not hold the same records ([ADR-0071](../adr/ADR-0071-no-record-goes-missing-unseen.md)). Treat it as a suspected personal-data or integrity breach until proven otherwise.

## Triggers and detection

* `SautiAuditChainDiverged`: `max(sauti_audit_chain_diverged) >= 1` for 1 minute.
* `SautiAuditCheckpointsStopped`: a relay leads, but `sauti_audit_checkpoints_total` has not grown for 2 hours, for 1 more hour. It comes about 3 hours after the last checkpoint, whatever `checkpoint_interval` is. Until a checkpoint succeeds, nothing compares the ledger with the witness, so `SautiAuditChainDiverged` cannot fire.
* Nightly `sautictl verify-ledger --dsn <audit_reader> --pubkey-file <published key> --witness-dir <witness copy>` (P0 schedule).
* Nightly `sautictl verify-coverage --dsn <op_readonly> --audit-dsn <audit_reader>` (P0 schedule), which prints a line for each of the first 100 gaps, the number of all, and then `COVERAGE FAILED`.
* `sauti_audit_chain_diverged` = 1 on outbox-relay: the checkpointer refused to sign. It returns to 0 on the next successful checkpoint, and when the instance stops leading: the next leader compares the ledger again at its first checkpoint.
* outbox-relay exits a leadership term with "refusing to checkpoint" when the witness store does not verify at takeover. During a term, the relay reads the witness again before every checkpoint; a note that does not parse or verify logs `audit checkpoint failed` with `witness note` and no checkpoint is signed until it is resolved.
* `sautictl verify-ledger` printing `WARNING: --witness-dir holds no checkpoints` and exiting 1: the witness copy is missing (unmounted volume, wrong path). The run refuses to report `ledger OK` without it. Restore the witness copy and re-run; do not switch the job to `--no-witness`.
* Every restore drill and every analytic restore.
* Output names `first_bad_seq` and the first problem.

## Impact

* **Dispatch is not affected**: the relay keeps appending and the operational store is unaffected.
* The audit trail's evidential value for fidelity, deviations and payments (ISP §5.5) is in question from `first_bad_seq` onwards.

## Diagnosis

1. Run `sautictl verify-ledger --dsn <audit_reader> --pubkey-file <published key> --witness-dir <witness copy>` and record the full output. **Always pass the witness.** A database owner who rewrites an entry, recomputes the chain and deletes the database checkpoints fools chain-only verification; only `witnesses_bad > 0` reveals it.
2. Each witness file `checkpoint-<seq>-<time>.txt` carries the signed head at that sequence. The last witness that still verifies proves the ledger was intact up to that sequence.
3. `sauti_audit_chain_diverged = 1`, or the outbox-relay log `AUDIT LEDGER DIVERGED`, means the relay refused to sign a new checkpoint because the ledger no longer holds the head of a witnessed checkpoint: the latest one, or any note it had not seen before (including one written by `sautictl checkpoint` during the term). Treat it exactly like a verification failure. `sautictl checkpoint` refuses in the same situation. A relay refusal that follows a manual checkpoint is not caused by it: the manual note is honest evidence that history changed after it was signed. Never delete or move a witness note to make the refusal stop.
4. Check `pg_stat_activity` and the PostgreSQL logs for superuser sessions, `ALTER TABLE … DISABLE TRIGGER`, and `UPDATE`/`DELETE` on `audit.entries` or `audit.checkpoints`.
5. Compare the stores: `sautictl verify-coverage --dsn <op_readonly> --audit-dsn <audit_reader>`. It works out each hash again from the record. The table gives the likely cause of a line, not a proof. Before you write a cause down, compare three things yourself: the record by its ID in the five logs, every outbox row that names it (there can be more than one, and the query is in the row `a record that is not what was entered`), and the ledger's entries for those rows. The ledger is proof only up to the last witnessed checkpoint.

   | Line | Likely cause |
   |---|---|
   | `an entry that is not in the ledger` | As `op_readonly`: `SELECT delivered_at FROM op.outbox WHERE id = '<ID of the line>';`. No time: the relay has not delivered it. Follow [outbox-relay-lag.md](outbox-relay-lag.md), whose checks of the queue and of the leader also hold when the lag metric is missing or stands still, and run this check again. A time: the relay may have delivered it since, so run this check again. If the line is still there, somebody marked the row as delivered, or took the entry out of the ledger. `verify-ledger` with the witness shows the second, but not if only entries after the last witnessed checkpoint were taken from the end |
   | `a record without its entry` | Somebody wrote a record past the write path, or removed its row from the outbox. Or its row names another record: then there is also a line of the next kind, about the same time, type and incident. Compare the two before you say what happened |
   | `an entry whose record is gone` | Somebody deleted the record, or moved it to another time. Or the record is still there, and somebody added a second row that names it or changed the time in its row. Or the row names the wrong record, and the right one is in a line `a record without its entry`. The line has the record's ID, or the ID of the row itself if the row's `event_id` is not an ID. As `op_readonly`, `SELECT id, payload FROM op.outbox WHERE id = '<ID of the line>';` finds a row only in the second case. Such a line says nothing about a deleted record: somebody wrote or changed the row. The relay delivers it if it can read the rest, because the ledger does not hold `event_id`. If there is also a line `an entry that cannot be read` with this ID, follow that one |
   | `a record that is not what was entered` | The record and its outbox row do not agree, so one of them was changed. The line has the record's ID. As `op_readonly`, find its row: `SELECT id, payload FROM op.outbox WHERE CASE WHEN pg_input_is_valid(payload ->> 'event_id', 'uuid') THEN (payload ->> 'event_id')::uuid = '<ID of the line>' ELSE id = '<ID of the line>' END;`. As `audit_reader`, find what the ledger has for that row: `SELECT * FROM audit.entries WHERE entry_id = '<id of the row>';`. If the row and the ledger agree, the record is not what was entered: somebody changed it, or a fault in the program or in the database's function entered something else. Look for a second case of the same type before you call it tampering. If they do not, the row or the ledger's entry was: see the next line. This is proof only as far as the ledger is: up to the last witnessed checkpoint. For a later entry, write down that the cause is not known |
   | `an entry that is not what the ledger holds` | The outbox row or the ledger entry was changed. `verify-ledger` with the witness says whether it was the ledger, but only up to the last witnessed checkpoint. Compare the entry's `seq` in `audit.entries` with that checkpoint's: for a later entry, either can have been changed |
   | `a ledger entry that the operational store does not know` | Its outbox row is gone or no longer has the topic `audit`: `SELECT topic FROM op.outbox WHERE id = '<id>';` with the ID that the line shows. Somebody removed or changed the row. The ledger still has the time, the type and the incident. They are proved only up to the last witnessed checkpoint. Compare the entry's `seq` with it: for a later entry, use evidence from outside both stores before you name a cause. Look for the record by the entry's `occurred_at`, which is the record's own time to the microsecond if neither was changed: for an event, as `op_readonly`, `SELECT id FROM op.incident_events WHERE recorded_at = '<occurred_at>' AND type = '<event_type>';`. The store's owner can work out its hash: `op.payload_sum(payload_salt, payload)`. If that is not the entry's `payload_sha256`, it is another record, or it was changed. If it is, the content is the same, but no hash holds the record's ID, so a copy with another ID looks the same: say that it is this record only with evidence from outside the store. If you find none, the record is gone, or its time or its type was changed, or the ledger's entry was, if it is younger than the last witnessed checkpoint: write down that this is not known |
   | `an entry whose ID was not made when the record was` | The database's clock moved by more than an hour, or somebody wrote the row by hand. It also stands for an entry whose ID is of a time more than 24 hours ahead |
   | `a record of a time that cannot be` | The record is dated more than 24 hours ahead of the database's clock, or before 2026. Somebody changed it, or the clock was wrong when it was made. With an outbox row's ID, the line is about an entry, and it also stands for an entry of a time before the comparison began. That is the time of the oldest record, or an hour before the oldest row if that is earlier. Nothing looked for its record |
   | `an entry that cannot be read` | See [outbox-poison-row.md](outbox-poison-row.md) |

   If there are more than 100 gaps, run it again with `--all` and keep the whole list: the ones that were not shown can have other causes.

   The check does not see a change to `actor_kind`, `seq` or `idem_key` of an event: no hash covers them (ADR-0071). Compare `seq` and `idem_key` with `op.event_keys`.

   After the operational store was restored from a backup, entries made after that backup show as `a ledger entry that the operational store does not know`. Compare their times with the time of the backup before you call it tampering.

### Checkpoints have stopped

This is the alert `SautiAuditCheckpointsStopped`. The relay leads and delivers entries, but signs nothing. An entry that was added since the last checkpoint can be changed without a trace.

1. Read the reason in the log of the outbox-relay that leads: `audit checkpoint failed`, once at each interval. [outbox-relay-lag.md](outbox-relay-lag.md), Diagnosis step 1, finds the leader.
2. Act on what the line says:
   - `AUDIT LEDGER DIVERGED` instead: go on with Diagnosis step 3 above, as SEV-1.
   - `witness note`: a note does not parse or verify. This can be tampering. Do not move or delete the note. Go on with Diagnosis step 1 above, as SEV-1.
   - `checkpoint: witness` or `read witness`: the witness directory (`SAUTI_WITNESS_DIR`) is full, not mounted or not writable. Correct that. Never give the relay an empty directory instead: it would sign without comparing.
   - `checkpoint: head`, `checkpoint: hash at` or `save checkpoint`: the audit store does not answer, or refuses. Check it with `pg_isready`, and its log.
   - `checkpoint: sign`: the key cannot be used.
   - neither line: the relay may change its leader before each interval ends. Look for repeated `outbox-relay is the active leader`.
3. The relay tries again at each interval. Wait for `audit checkpoint signed`, then run `sautictl verify-ledger` with the witness (Diagnosis step 1 above). `ledger OK` closes this alert. If it fails, go on with this runbook as SEV-1.

## Mitigation

1. **Preserve evidence first**: take a ZFS snapshot of the audit database host and copy the witness directory read-only. Do not "repair" the ledger.
2. Revoke any credential that could have been used and rotate the `audit_owner` password through OpenBao.
3. Restore the audit store from the most recent backup whose ledger verifies up to the last good checkpoint into a side instance, for comparison only.
4. Record the event in the breach register and open a breach case (ISP §7).

## Escalation

* Immediately: the DPO and the Company Secretary, by voice.
* Within 24 hours: internal notice to the CEO, DPO, Company Secretary and PI (ISP §7).
* Immediately: PDPO notification under DPPA s.23 (`due_immediate` on the breach register; Form 7). R12's 24 h / 48 h / 72 h / 7 day clocks remain internal ISP timers. Within 7 days: the ethics committee, for study data. PDPO registration itself is out of scope.

## Verification

Close only when all of these hold:

1. `sautictl verify-ledger --dsn <audit_reader DSN of the active audit store> --pubkey-file <published key> --witness-dir <witness copy>`, run against the **active** ledger (the one outbox-relay appends to), reports `ledger OK` with `witnesses_bad=0`. A `ledger OK` from the side instance restored in Mitigation step 3, or from a run with `--no-witness`, does not allow closure: the side instance is for comparison only, and the active ledger may still hold altered history.
2. `sautictl verify-coverage --all --dsn <operational store> --audit-dsn <audit store>` ran after the affected period, on the two stores that are in use and not on a restored copy: the time in its line `records before …` is later than the end of that period, because it leaves out younger records. This holds for both answers:
   - it reports `coverage OK`; or
   - the breach case lists every gap that it names, with its cause, and their number is the one in `gaps=`. A gap stays: nobody repairs the records.
3. The breach case records the root cause.

## References

ADR-0005; ADR-0071; `docs/reference/audit-canonical-encoding.md`; `internal/audit/verify.go`; `internal/audit/reconcile.go`; ISP §5.5, §7.
