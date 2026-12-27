-- The records against the outbox and the ledger (sautictl verify-coverage; ADR-0071).

-- name: AuditSpan :one
SELECT coalesce(s.began, s.now)::timestamptz AS began, s.now::timestamptz AS now FROM op.audit_span() AS s(began, now);

-- name: AuditGaps :many
SELECT g.problem::text AS problem, g.event_id::uuid AS event_id, g.event_type::text AS event_type, g.incident_id::uuid AS incident_id
FROM op.audit_gaps(sqlc.arg(from_at)::timestamptz, sqlc.arg(to_at)::timestamptz) AS g(problem, event_id, event_type, incident_id);

-- name: AuditMisdated :many
SELECT g.event_id::uuid AS event_id, g.event_type::text AS event_type, g.incident_id::uuid AS incident_id
FROM op.audit_misdated(sqlc.arg(after_at)::timestamptz) AS g(event_id, event_type, incident_id);

-- name: AuditEntriesAfter :many
-- No "after" is the first page: every UUID is an ID that a hand can write.
SELECT id, payload FROM op.outbox
WHERE topic = 'audit' AND (sqlc.narg(after)::uuid IS NULL OR id > sqlc.narg(after)::uuid)
ORDER BY id
LIMIT sqlc.arg(page_size)::int;

-- name: AuditEntriesKnown :many
SELECT id, payload FROM op.outbox WHERE topic = 'audit' AND id = ANY (sqlc.arg(ids)::uuid[]);
