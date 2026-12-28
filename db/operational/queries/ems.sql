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
SELECT i.id, i.version, count(e.id)::int AS calls
FROM op.incidents i
LEFT JOIN op.incident_events e
       ON e.incident_id = i.id AND e.type = 'incident.flagged' AND e.payload ->> 'flag' = 'ems_desk_called'
WHERE i.severity = 'red'
  AND i.t2 >= clock_timestamp() - sqlc.arg(max_age)::interval
  AND i.state NOT IN ('closed', 'merged')
  AND NOT i.flags && ARRAY['ems_desk_seen', 'ems_desk_unanswered', 'ems_phoned_in']
GROUP BY i.id, i.version, i.t2
HAVING coalesce(max(e.recorded_at) <= clock_timestamp() - sqlc.arg(retry)::interval, true)
ORDER BY i.t2
LIMIT sqlc.arg(max_rows)::int;

-- name: DeskSilences :many
-- Open red incidents of the last day that no person at the 912 desk has
-- confirmed, and of which no coordinator has been told (ADR-0073): retry after
-- the first call, or after dispatch began if there was none, and at once if Sauti
-- has stopped calling. It depends on no call: not on a free line, and not on the
-- age at which Sauti stops ringing 912.
SELECT i.id, i.version, count(e.id)::int AS calls
FROM op.incidents i
LEFT JOIN op.incident_events e
       ON e.incident_id = i.id AND e.type = 'incident.flagged' AND e.payload ->> 'flag' = 'ems_desk_called'
WHERE i.severity = 'red'
  AND i.t2 >= clock_timestamp() - interval '1 day'
  AND i.state NOT IN ('closed', 'merged')
  AND NOT i.flags && ARRAY['ems_desk_seen', 'ems_phoned_in']
  AND NOT EXISTS (SELECT FROM op.incident_events t
                   WHERE t.incident_id = i.id AND t.type = 'incident.escalated' AND t.payload ->> 'reason' = 'ems_desk_unconfirmed')
GROUP BY i.id, i.version, i.t2, i.flags
HAVING 'ems_desk_unanswered' = ANY (i.flags) OR coalesce(min(e.recorded_at), i.t2) <= clock_timestamp() - sqlc.arg(retry)::interval
ORDER BY i.t2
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
