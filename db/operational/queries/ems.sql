-- The link with the 912 centre (ADR-0063). Reads only: what the link writes are
-- incident.flagged events through op.append_incident_event.

-- name: EMSChanges :many
-- Incidents that may be shared, with their version, since a moment.
SELECT i.id, i.version
FROM op.incidents i
WHERE i.t2 IS NOT NULL
  AND i.severity = ANY(sqlc.arg(severities)::text[])
  AND i.updated_at >= sqlc.arg(since)::timestamptz
ORDER BY i.t2, i.id;

-- name: GazetteerStatus :many
SELECT v.version, v.status FROM op.gazetteer_versions v WHERE v.version = sqlc.arg(version)::text;

-- name: DueDeskCalls :many
-- Open red incidents that no person at the 912 desk has confirmed, whose last
-- call is long enough ago. 912 is not rung about a case that it phoned in.
-- overdue: the time for one call has passed since dispatch began.
-- too_late: 912 is not rung any more about a case this old. It is listed for a
-- day, until a coordinator has been told that nobody confirmed (ADR-0073).
SELECT i.id, i.version, count(e.id)::int AS calls,
       (i.t2 <= clock_timestamp() - sqlc.arg(retry)::interval)::boolean AS overdue,
       (i.t2 < clock_timestamp() - sqlc.arg(max_age)::interval)::boolean AS too_late
FROM op.incidents i
LEFT JOIN op.incident_events e
       ON e.incident_id = i.id AND e.type = 'incident.flagged' AND e.payload ->> 'flag' = 'ems_desk_called'
WHERE i.severity = 'red'
  AND i.t2 >= clock_timestamp() - interval '1 day'
  AND (i.t2 >= clock_timestamp() - sqlc.arg(max_age)::interval
       OR NOT EXISTS (SELECT FROM op.incident_events t
                       WHERE t.incident_id = i.id AND t.type = 'incident.escalated' AND t.payload ->> 'reason' = 'ems_desk_unconfirmed'))
  AND i.state NOT IN ('closed', 'merged')
  AND NOT i.flags && ARRAY['ems_desk_seen', 'ems_desk_unanswered', 'ems_phoned_in']
GROUP BY i.id, i.version, i.t2
HAVING coalesce(max(e.recorded_at) <= clock_timestamp() - sqlc.arg(retry)::interval, true)
ORDER BY too_late, i.t2
LIMIT sqlc.arg(max_rows)::int;

-- name: IncidentFlagged :many
SELECT (sqlc.arg(flag)::text = ANY (i.flags))::boolean AS flagged FROM op.incidents i WHERE i.id = sqlc.arg(id)::uuid;

-- name: AmbulanceNeeded :many
-- The last word of the responders about an ambulance, if there is one.
SELECT e.payload ->> 'flag' = 'ems_ambulance_needed' AS needed
FROM op.incident_events e
WHERE e.incident_id = sqlc.arg(incident_id)::uuid AND e.type = 'incident.flagged'
  AND e.payload ->> 'flag' IN ('ems_ambulance_needed', 'ems_ambulance_not_needed')
ORDER BY e.seq DESC
LIMIT 1;
