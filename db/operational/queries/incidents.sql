-- name: OpenIncident :one
SELECT o.incident_id::uuid AS incident_id, o.reference::text AS reference, o.event_id::uuid AS event_id,
       o.t1::timestamptz AS t1, o.created::boolean AS created
FROM op.open_incident(
    sqlc.arg(reference)::text, sqlc.arg(channel)::text, sqlc.arg(session_id)::uuid,
    sqlc.arg(provider_session_id)::text, sqlc.narg(phone_ct)::bytea, sqlc.narg(phone_key_id)::text,
    sqlc.narg(phone_mac)::bytea, sqlc.narg(phone_mac_key_id)::text, sqlc.narg(network_code)::text,
    sqlc.arg(idem_key)::text
) AS o(incident_id, reference, event_id, t1, created);

-- name: AppendEvent :one
SELECT a.event_id::uuid AS event_id, a.seq::bigint AS seq, a.recorded_at::timestamptz AS recorded_at,
       a.new_state::text AS new_state, a.duplicate::boolean AS duplicate
FROM op.append_incident_event(
    sqlc.arg(incident_id)::uuid, sqlc.arg(expected_version)::bigint, sqlc.arg(type)::text,
    sqlc.arg(payload)::jsonb, sqlc.arg(actor_kind)::text, sqlc.narg(staff_id)::uuid,
    sqlc.arg(idem_key)::text, sqlc.narg(logic_version)::text
) AS a(event_id, seq, recorded_at, new_state, duplicate);

-- name: ListEvents :many
SELECT id, incident_id, seq, type, recorded_at, actor_kind, staff_id, payload, idem_key, logic_version
FROM op.incident_events
WHERE incident_id = sqlc.arg(incident_id)::uuid
ORDER BY seq;

-- name: GetIncident :one
SELECT id, reference, channel, state, version, severity, logic_version,
       t1, t2, t3, t4, t5, t6, t7, escalated, flags, merged_into,
       language, danger, category, age_band, specific_danger, ward, landmark,
       last_screen, zone_col, zone_row, location_quality, created_at, absorbed
FROM op.incidents
WHERE id = sqlc.arg(id)::uuid;

-- name: ListIncidentIDs :many
SELECT id FROM op.incidents ORDER BY id;

-- name: ClaimOutbox :many
SELECT id, payload FROM op.claim_outbox(sqlc.arg(topic)::text, sqlc.arg(max_rows)::int);

-- name: MarkOutboxDelivered :one
SELECT op.mark_outbox_delivered(sqlc.arg(ids)::uuid[])::int AS marked;

-- name: DefaultPartitionRows :one
SELECT op.default_partition_rows()::bigint AS n;

-- name: EnsureEventPartitions :one
SELECT p.created::int AS created, p.failed::text[] AS failed
FROM op.ensure_event_partitions(sqlc.arg(months_ahead)::int) AS p(created, failed);

-- name: EventPartitionsAhead :one
SELECT op.event_partitions_ahead()::int AS months;

-- name: LookupUSSDStep :many
SELECT response, end_session, consumed_len, input_mac, mac_key_id, incident_id, prompt_kind, matched_landmark FROM op.ussd_steps
WHERE provider = sqlc.arg(provider)::text AND provider_session_id = sqlc.arg(provider_session_id)::text
  AND input_mac = ANY (sqlc.arg(input_macs)::bytea[]);

-- name: LatestUSSDStep :many
SELECT response, end_session, consumed_len, input_mac, mac_key_id, incident_id, prompt_kind, matched_landmark FROM op.ussd_steps
WHERE provider = sqlc.arg(provider)::text AND provider_session_id = sqlc.arg(provider_session_id)::text
ORDER BY consumed_len DESC, created_at DESC
LIMIT 1;

-- name: SaveUSSDStep :exec
INSERT INTO op.ussd_steps (provider, provider_session_id, input_mac, mac_key_id, consumed_len, response, end_session,
                           incident_id, prompt_kind, matched_landmark)
VALUES (sqlc.arg(provider)::text, sqlc.arg(provider_session_id)::text, sqlc.arg(input_mac)::bytea,
        sqlc.arg(mac_key_id)::text, sqlc.arg(consumed_len)::int, sqlc.arg(response)::text,
        sqlc.arg(end_session)::boolean, sqlc.narg(incident_id)::uuid, sqlc.arg(prompt_kind)::text,
        sqlc.arg(matched_landmark)::text)
ON CONFLICT DO NOTHING;

-- name: StoreIdentifier :one
SELECT op.store_identifier(sqlc.arg(id)::uuid, sqlc.arg(incident_id)::uuid, sqlc.arg(kind)::text,
                           sqlc.arg(ct)::bytea, sqlc.arg(key_id)::text, sqlc.arg(idem_key)::text)::uuid AS id;

-- name: ResumeSession :one
SELECT r.incident_id::uuid AS incident_id, r.reference::text AS reference, r.event_id::uuid AS event_id,
       r.t1::timestamptz AS t1, r.created::boolean AS created
FROM op.resume_session(
    sqlc.arg(incident_id)::uuid, sqlc.arg(channel)::text, sqlc.arg(session_id)::uuid,
    sqlc.arg(provider_session_id)::text, sqlc.narg(phone_ct)::bytea, sqlc.narg(phone_key_id)::text,
    sqlc.narg(phone_mac)::bytea, sqlc.narg(phone_mac_key_id)::text, sqlc.narg(network_code)::text,
    sqlc.arg(idem_key)::text
) AS r(incident_id, reference, event_id, t1, created);

-- name: UnfinishedReports :many
-- The unfinished reports of these numbers with something new in the window, from
-- the caller or from Sauti. Every caller waits for this query, and most have no
-- such report. So it leaves out op.incident_events (LastHeard): PostgreSQL plans
-- each month of it, and that takes longer every month. A case that 912 phoned in
-- is not the caller's to go on with, even if 912 gave their number (ADR-0073).
SELECT DISTINCT i.id FROM op.sessions s JOIN op.incidents i ON i.id = s.incident_id
WHERE s.phone_mac = ANY (sqlc.arg(macs)::bytea[]) AND s.channel <> 'console'
  AND i.state NOT IN ('closed', 'merged') AND (i.last_screen < 8 OR i.t2 IS NULL)
  AND i.updated_at >= clock_timestamp() - sqlc.arg(window_seconds)::int * interval '1 second';

-- name: OpenedAs :one
-- Whether the case was opened under one of these idempotency keys (ADR-0073).
SELECT EXISTS (SELECT 1 FROM op.incident_events e
                WHERE e.incident_id = sqlc.arg(incident_id)::uuid AND e.seq = 1
                  AND e.idem_key = ANY (sqlc.arg(idem_keys)::text[]));

-- name: ClassifiedRed :one
-- Whether the report was classified red itself (ADR-0073). A report that joins a
-- case may raise the severity of the case, and leaves no classification there.
SELECT EXISTS (SELECT FROM op.incident_events c
                WHERE c.incident_id = sqlc.arg(incident_id)::uuid AND c.type = 'incident.classified' AND c.payload ->> 'severity' = 'red');

-- name: LastHeard :many
-- Those of these incidents in which their caller did something within the window,
-- the latest first. What Sauti records (an escalation) is no news from the
-- caller: an old report would take in the answers about a new emergency.
SELECT e.incident_id FROM op.incident_events e
WHERE e.incident_id = ANY (sqlc.arg(ids)::uuid[]) AND e.actor_kind = 'caller'
GROUP BY e.incident_id
HAVING max(e.recorded_at) >= clock_timestamp() - sqlc.arg(window_seconds)::int * interval '1 second'
ORDER BY max(e.recorded_at) DESC;

-- name: ReportWaits :one
-- Whether nobody has accepted the report and its caller cannot go on with it.
-- finished is what was true before the caller rang back: a report that they
-- finish in this call has not waited.
SELECT EXISTS (
    SELECT 1 FROM op.incidents i
     WHERE i.id = sqlc.arg(id)::uuid AND i.state = 'dispatching'
       AND (sqlc.arg(finished)::boolean OR NOT EXISTS (
           SELECT 1 FROM op.incident_events e
            WHERE e.incident_id = i.id AND e.actor_kind = 'caller'
              AND e.recorded_at >= clock_timestamp() - sqlc.arg(window_seconds)::int * interval '1 second'))
)::boolean AS waits;

-- name: SessionCount :one
-- How many sessions, on either channel, have worked on the incident.
SELECT count(*)::int AS sessions FROM op.sessions WHERE incident_id = sqlc.arg(incident_id)::uuid;

-- name: OpenReportsForCaller :many
-- The masked bridge (op_ivr): the open incidents that these numbers had a session
-- in (their own, or the incidents that those were merged into), assigned or not.
-- Those that nobody has accepted come first, the finished ones before the others:
-- they always wait, so no newer report takes their place among the 20. Within each
-- group the latest session comes first. Which of them waits for somebody depends on the time as well
-- (ReportWaits), so whoever asks looks at each: one never stands for the others.
-- Dispatch begins before the last question, so a report can wait for a helper and
-- still be unfinished. It is finished for this caller too if theirs was merged
-- into it, or if 912 phoned it in with their number: they cannot go on with it
-- (FindResumable), whatever its own caller does. A case that 912 phoned in and
-- that was merged gives its number no report here (op.bridge_targets_for_caller).
SELECT i.id, (i.state = 'dispatching')::boolean AS unaccepted,
       (i.last_screen >= 8 OR NOT mine.own)::boolean AS finished
FROM (SELECT coalesce(m.merged_into, m.id) AS id, bool_or(m.merged_into IS NULL AND x.channel <> 'console') AS own, max(x.started_at) AS last
        FROM op.sessions x JOIN op.incidents m ON m.id = x.incident_id
       WHERE x.phone_mac = ANY (sqlc.arg(macs)::bytea[]) AND (m.merged_into IS NULL OR x.channel <> 'console')
       GROUP BY 1) mine
JOIN op.incidents i ON i.id = mine.id
WHERE i.state NOT IN ('closed', 'merged')
ORDER BY (i.state = 'dispatching') DESC, (i.state = 'dispatching' AND (i.last_screen >= 8 OR NOT mine.own)) DESC, mine.last DESC
LIMIT 20;

-- name: UnacknowledgedEscalation :many
-- An incident's escalations no coordinator has acknowledged
-- (op.acknowledge_coordinator_call), one row per (reason, role), oldest
-- first: a merge carries each to the survivor as it was recorded (F-06).
SELECT d.reason::text AS reason, d.role::text AS role FROM (
    SELECT DISTINCT ON (e.payload ->> 'reason', coalesce(e.payload ->> 'role', ''))
           coalesce(e.payload ->> 'reason', '') AS reason, coalesce(e.payload ->> 'role', '') AS role, e.seq
      FROM op.incident_events e
      LEFT JOIN op.coordinator_calls c ON c.incident_id = e.incident_id
     WHERE e.incident_id = sqlc.arg(id)::uuid AND e.type = 'incident.escalated' AND e.seq > coalesce(c.acked_seq, 0)
     ORDER BY e.payload ->> 'reason', coalesce(e.payload ->> 'role', ''), e.seq) d
ORDER BY d.seq;

-- name: EscalationAcknowledged :many
-- Whether a coordinator has acknowledged the incident's escalations up to seq
-- (op_ivr): a call that a new leader finds may announce one of those.
SELECT (c.acked_seq >= sqlc.arg(seq)::bigint)::boolean AS acknowledged
  FROM op.coordinator_calls c WHERE c.incident_id = sqlc.arg(id)::uuid;

-- name: ListOpenEscalations :many
-- sautictl escalations (op_readonly; F-08): every open incident with an
-- escalation no coordinator has acknowledged — each distinct (reason, role)
-- pair, as the claim, the age of the oldest, the rings since the last
-- acknowledgement and the last ring's age, on the database's clock (-1:
-- never rung) — in the coordinator line's order (op.coordinator_rank), then
-- oldest.
SELECT i.reference::text AS reference, coalesce(i.severity, '')::text AS severity,
       u.reasons::text[] AS reasons, u.roles::text[] AS roles,
       extract(epoch FROM clock_timestamp() - u.oldest)::float8 AS oldest_seconds,
       coalesce(c.calls, 0)::int AS rings,
       coalesce(extract(epoch FROM clock_timestamp() - c.last_call_at), -1)::float8 AS last_ring_seconds
FROM op.incidents i
LEFT JOIN op.coordinator_calls c ON c.incident_id = i.id
CROSS JOIN LATERAL (
    SELECT min(d.first_at) AS oldest, array_agg(d.reason ORDER BY d.seq) AS reasons, array_agg(d.role ORDER BY d.seq) AS roles
      FROM (SELECT DISTINCT ON (e.payload ->> 'reason', coalesce(e.payload ->> 'role', ''))
                   e.payload ->> 'reason' AS reason, coalesce(e.payload ->> 'role', '') AS role, e.seq,
                   min(e.recorded_at) OVER () AS first_at
              FROM op.incident_events e
             WHERE e.incident_id = i.id AND e.type = 'incident.escalated' AND e.seq > coalesce(c.acked_seq, 0)
             ORDER BY e.payload ->> 'reason', coalesce(e.payload ->> 'role', ''), e.seq DESC) d) u
WHERE i.state NOT IN ('closed', 'merged') AND u.reasons IS NOT NULL
ORDER BY op.coordinator_rank(i.severity, i.danger), u.oldest;

-- name: ListLocationCallbacks :many
-- sautictl escalations, tasks (op_readonly): open incidents located only to
-- their ward, which a coordinator must call back for the place (M5 makes the
-- call), most severe first, then oldest.
SELECT i.reference::text AS reference, coalesce(i.severity, '')::text AS severity,
       extract(epoch FROM clock_timestamp() - i.t1)::float8 AS age_seconds
FROM op.incidents i
WHERE i.state NOT IN ('closed', 'merged') AND 'needs_location_callback' = ANY (i.flags)
ORDER BY op.coordinator_rank(i.severity, i.danger), i.t1;

-- name: MostReportsFromOneNumber :one
-- The most emergencies that one phone number has opened within the window. A
-- count only: intake-gw exports it, so that a person hears of a number that
-- keeps reporting. It is never blocked (nobody is turned away). now(), not
-- clock_timestamp(): only a stable time can use the index. A report opened
-- earlier and taken up again does not count, nor does a case that a coordinator
-- entered: nobody rang Sauti from that number.
SELECT coalesce(max(n.reports), 0)::int AS reports FROM (
    SELECT count(DISTINCT s.incident_id) AS reports FROM op.sessions s
      JOIN op.incidents i ON i.id = s.incident_id
     WHERE s.started_at >= now() - sqlc.arg(within)::interval AND s.phone_mac IS NOT NULL AND s.channel <> 'console'
       AND i.created_at >= now() - sqlc.arg(within)::interval
     GROUP BY s.phone_mac) n;

-- name: ClockWindow :one
-- Which window of the given length (seconds) the database's clock is in: an
-- idempotency key that carries it repeats only within the window.
SELECT floor(extract(epoch FROM clock_timestamp()) / sqlc.arg(seconds)::int)::bigint AS bucket;

-- name: IVRCallIncident :many
-- The incident of a voice call, from its call ID (the IVR session's provider
-- ID): ivr-controller escalates a call it adopted after a restart (op_ivr).
-- A call merged into another incident resolves to its survivor, the
-- incident that takes escalations. report_id is the caller's own.
SELECT coalesce(i.merged_into, i.id)::uuid AS incident_id, i.id AS report_id FROM op.sessions s
JOIN op.incidents i ON i.id = s.incident_id
WHERE s.channel = 'ivr' AND s.provider_session_id = sqlc.arg(call_id)::text
LIMIT 1;

-- name: BridgeCallLeft :many
-- The incident of a bridge call, or its survivor: ivr-controller escalates a
-- call that an earlier leader left behind (op_ivr). NULL once it has closed.
SELECT s.id AS incident_id, (b.answered_at IS NULL AND b.ended_at IS NULL)::boolean AS waiting,
    (b.answered_at IS NOT NULL)::boolean AS answered
FROM op.bridge_calls b
JOIN op.incidents i ON i.id = b.incident_id
LEFT JOIN op.incidents s ON s.id = coalesce(i.merged_into, i.id) AND s.state <> 'closed'
WHERE b.id = sqlc.arg(id)::uuid;

-- name: ListIdle :many
-- An idle incident is listed until the sweeper flags it abandoned, and again
-- while an abandonment owes its escalation: a caller who resumed an
-- abandoned incident, answered danger yes, was classified red or gave a ward
-- other than "somewhere else", and dropped again before T2. The flag is
-- never cleared, and escalated is sticky. The second condition is
-- intake.AbandonmentEscalation's rule; an integration test holds the two
-- together.
SELECT id, danger, category, severity, (t2 IS NOT NULL)::boolean AS dispatched, ward FROM op.incidents
WHERE state NOT IN ('closed', 'merged') AND (last_screen < 8 OR t2 IS NULL)
  AND updated_at < clock_timestamp() - sqlc.arg(idle_seconds)::int * interval '1 second'
  AND (NOT ('abandoned' = ANY (flags))
       OR (NOT escalated AND t2 IS NULL AND ward IS DISTINCT FROM 'elsewhere'
           AND (danger = 'yes' OR severity = 'red' OR ward IS NOT NULL)))
ORDER BY updated_at
LIMIT 500;

-- name: ToldOfRed :one
-- Whether the coordinator line has rung as red_report (ADR-0073) about the case of
-- this report: about the case itself, or about a report that has joined it. A
-- merge takes an acknowledged ring no further, so it stays with its report.
SELECT EXISTS (SELECT FROM op.incidents m JOIN op.incidents i ON i.id = coalesce(m.merged_into, m.id)
                 JOIN op.incident_events e
                   ON e.incident_id = ANY (array_append(ARRAY(SELECT k::uuid FROM jsonb_object_keys(i.absorbed) AS k), i.id))
                WHERE m.id = sqlc.arg(incident_id)::uuid AND e.type = 'incident.escalated' AND e.payload ->> 'reason' = 'red_report');

-- name: UntoldRed :many
-- Open cases with a red report of the last day whose place is known, and about
-- which the coordinator line has never been rung as red_report (ToldOfRed). The
-- report may be one that has joined the case. What counts is how each report was
-- classified itself: joining raises the severity of the case. One that a
-- coordinator entered counts only if it was left unfinished: no answer came from
-- the form for a while. What Sauti records about the case is no such answer.
SELECT i.id FROM op.incidents i
WHERE i.state NOT IN ('closed', 'merged')
  AND NOT EXISTS (SELECT FROM op.incident_events e
                   WHERE e.incident_id = ANY (array_append(ARRAY(SELECT k::uuid FROM jsonb_object_keys(i.absorbed) AS k), i.id))
                     AND e.type = 'incident.escalated' AND e.payload ->> 'reason' = 'red_report')
  AND EXISTS (SELECT FROM op.incidents r
               WHERE r.id = ANY (array_append(ARRAY(SELECT k::uuid FROM jsonb_object_keys(i.absorbed) AS k), i.id))
                 AND r.landmark IS NOT NULL AND r.created_at >= clock_timestamp() - interval '1 day'
                 AND (r.channel <> 'console'
                      OR r.last_screen < 8
                         AND NOT EXISTS (SELECT FROM op.incident_events h
                                          WHERE h.incident_id = r.id AND h.actor_kind = 'caller'
                                            AND h.recorded_at >= clock_timestamp() - sqlc.arg(idle_seconds)::int * interval '1 second'))
                 AND EXISTS (SELECT FROM op.incident_events c
                              WHERE c.incident_id = r.id AND c.type = 'incident.classified' AND c.payload ->> 'severity' = 'red'))
ORDER BY i.created_at
LIMIT 500;

-- name: DedupCandidates :many
-- Read and locked FOR SHARE (op.dedup_candidates, migration 0017): the rule
-- decides on current rows, which cannot change before the merge commits.
SELECT c.id::uuid AS id, c.category::text AS category, c.zone_col::int AS zone_col, c.zone_row::int AS zone_row,
       coalesce(c.location_quality, '')::text AS location_quality, coalesce(c.severity, '')::text AS severity,
       c.escalated::boolean AS escalated, c.t1::timestamptz AS t1, c.t2::timestamptz AS t2
FROM op.dedup_candidates(
    sqlc.arg(category)::text, sqlc.arg(col)::int, sqlc.arg(row_index)::int, sqlc.arg(dist)::int,
    sqlc.arg(t1)::timestamptz, sqlc.arg(window_seconds)::int, sqlc.arg(id)::uuid
) AS c(id, category, zone_col, zone_row, location_quality, severity, escalated, t1, t2);

-- name: SplitIncident :exec
SELECT op.split_incident(sqlc.arg(survivor)::uuid, sqlc.arg(member)::uuid, sqlc.arg(staff)::uuid);

-- name: RegisterResponder :exec
SELECT op.register_responder(sqlc.arg(id)::uuid, sqlc.arg(role)::text, sqlc.arg(name_ct)::bytea, sqlc.arg(name_key_id)::text,
    sqlc.arg(phone_ct)::bytea, sqlc.arg(phone_key_id)::text, sqlc.arg(phone_mac)::bytea, sqlc.arg(phone_mac_key_id)::text,
    sqlc.arg(ward)::text, sqlc.arg(stage)::text, sqlc.narg(certified_at)::timestamptz, sqlc.narg(insured_until)::timestamptz,
    sqlc.arg(kit_ok)::boolean, sqlc.arg(research_consent)::boolean);

-- name: RegisterResponderOnce :one
SELECT op.register_responder_once(sqlc.arg(id)::uuid, sqlc.arg(role)::text, sqlc.arg(name_ct)::bytea, sqlc.arg(name_key_id)::text,
    sqlc.arg(phone_ct)::bytea, sqlc.arg(phone_key_id)::text, sqlc.arg(phone_mac)::bytea, sqlc.arg(phone_mac_key_id)::text,
    sqlc.arg(ward)::text, sqlc.arg(stage)::text, sqlc.arg(lookup)::bytea[])::boolean AS registered;

-- name: SetResponderGates :exec
SELECT op.set_responder_gates(sqlc.arg(id)::uuid, sqlc.narg(certified_at)::timestamptz, sqlc.narg(insured_until)::timestamptz,
    sqlc.arg(kit_ok)::boolean, sqlc.arg(status)::text);

-- name: SetResponderQualifications :exec
SELECT op.set_responder_qualifications(sqlc.arg(id)::uuid, sqlc.narg(certified_until)::timestamptz,
    sqlc.arg(skills)::text[], sqlc.arg(scope_of_practice)::text, sqlc.arg(cadre_affiliation)::text);

-- name: SetAvailability :one
SELECT a.period_from::timestamptz AS period_from, a.period_until::timestamptz AS period_until
FROM op.set_availability(sqlc.arg(id)::uuid, sqlc.arg(available)::boolean, sqlc.arg(source)::text) AS a(period_from, period_until);

-- name: ListResponders :many
SELECT r.id, r.role, r.ward, r.stage, r.certified_at, r.certified_until, r.insured_until, r.kit_ok,
       r.research_consent, r.status, r.skills, r.scope_of_practice, r.cadre_affiliation,
       lower(a.period)::timestamptz AS available_from, upper(a.period)::timestamptz AS available_until
FROM op.responders r
LEFT JOIN LATERAL (SELECT period FROM op.availability v WHERE v.responder_id = r.id ORDER BY lower(v.period) DESC LIMIT 1) a ON true
ORDER BY r.id;

-- name: ResponderByPhone :many
SELECT id FROM op.responders WHERE phone_mac = ANY (sqlc.arg(macs)::bytea[]) AND status <> 'retired' LIMIT 2;

-- Dispatch watchdog (review I8): dispatched incidents with no alert (T3) and
-- no dispatch escalation of any kind, T2 older than after — dispatch-worker
-- has not acted on them. Read by intake-gw's leader, a separate process.
-- name: ListStalledDispatch :many
SELECT i.id FROM op.incidents i
WHERE i.state = 'dispatching' AND i.t3 IS NULL AND i.t2 < clock_timestamp() - sqlc.arg(after)::interval
  AND NOT EXISTS (
      SELECT 1 FROM op.incident_events e
       WHERE e.incident_id = i.id AND e.type = 'incident.escalated'
         AND e.payload ->> 'reason' IN ('no_eligible_responder', 'no_responder_nearby', 'red_no_acceptance',
                                        'forwarded_to_facility', 'no_facility_acknowledged', 'dispatch_suspended',
                                        'dispatch_error', 'dispatch_stalled'))
ORDER BY i.t2
LIMIT 500;

-- Dispatch watchdog, F-05: an incident whose patient still waits and whose
-- dispatch timer is overdue by after and not leased (no worker is processing
-- it), T3 or not: dispatch-worker died or is stuck. One role accepted leaves
-- the other role's alerts, the stand-downs, the caller's message and the
-- 20-minute follow-up to the worker, so assigned and on_scene count too. Read by
-- intake-gw's leader (op_intake), a page at a time after (from_due, from_id),
-- so no overdue timer hides behind the first page.
-- name: ListOverdueDispatch :many
SELECT t.incident_id::uuid AS id, t.due_at::timestamptz AS due_at FROM op.dispatch_timers t
JOIN op.incidents i ON i.id = t.incident_id
WHERE i.state IN ('dispatching', 'assigned', 'on_scene') AND t.due_at < clock_timestamp() - sqlc.arg(after)::interval
  AND (t.lease_until IS NULL OR t.lease_until < clock_timestamp())
  AND (t.due_at, t.incident_id) > (sqlc.arg(from_due)::timestamptz, sqlc.arg(from_id)::uuid)
ORDER BY t.due_at, t.incident_id
LIMIT sqlc.arg(max_rows)::int;
