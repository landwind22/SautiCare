-- The time, and a number that puts boards in order. It has two parts. The first is how
-- many transactions had finished when this snapshot was taken: it belongs to the data that
-- the snapshot sees, and every commit makes it larger. The second is the transaction number
-- that this read takes for itself. It orders two reads that nothing finished between, and
-- once this read is over it counts in the first part too. So no two boards have the same
-- number, and a later one has the larger. Only the primary can give one.
-- name: ConsoleBoardMoment :one
SELECT clock_timestamp()::timestamptz AS now,
       ((s.finished << 20) + least(pg_current_xact_id()::text::bigint - s.finished, (1 << 20) - 1))::bigint AS sequence
  FROM (SELECT pg_snapshot_xmax(p)::text::bigint - (SELECT count(*) FROM pg_snapshot_xip(p)) AS finished
          FROM pg_current_snapshot() AS p) AS s;

-- name: ConsoleBoardCursor :one
SELECT coalesce((SELECT max(i.updated_at) FROM op.incidents i), to_timestamp(0))::timestamptz AS incidents_at,
       coalesce((SELECT max(c.changed_at) FROM op.dispatch_control c), to_timestamp(0))::timestamptz AS control_at,
       coalesce((SELECT max(greatest(cc.acknowledged_at, cc.last_call_at)) FROM op.coordinator_calls cc), to_timestamp(0))::timestamptz AS calls_at,
       coalesce((SELECT max(f.updated_at) FROM op.follow_ups f), to_timestamp(0))::timestamptz AS followups_at,
       coalesce((SELECT max(d.updated_at) FROM op.dsr_requests d), to_timestamp(0))::timestamptz AS dsr_at,
       coalesce((SELECT max(b.updated_at) FROM op.breach_register b), to_timestamp(0))::timestamptz AS breach_at,
       coalesce((SELECT c.changed_at FROM op.availability_clock c WHERE c.id = true), to_timestamp(0))::timestamptz AS availability_at,
       coalesce((SELECT max(r.updated_at) FROM op.responders r), to_timestamp(0))::timestamptz AS responders_at,
       (SELECT count(*)::bigint FROM op.incidents) AS incident_count;

-- name: ConsoleTaskCounts :one
SELECT (SELECT count(*)::int FROM op.incidents i
         WHERE i.state NOT IN ('closed', 'merged')) AS active_incidents,
       (SELECT count(*)::int FROM op.incidents i
         WHERE i.state NOT IN ('closed', 'merged') AND 'needs_location_callback' = ANY (i.flags)) AS location_callbacks,
       (SELECT count(*)::int FROM op.incidents i
         WHERE i.state NOT IN ('closed', 'merged') AND NOT 'ems_desk_seen' = ANY (i.flags)
           AND ('ems_desk_unanswered' = ANY (i.flags)
                OR ('ems_desk_called' = ANY (i.flags) AND NOT EXISTS (
                    SELECT 1 FROM op.incident_events e
                     WHERE e.incident_id = i.id AND e.type = 'incident.flagged' AND e.payload ->> 'flag' = 'ems_desk_called'
                       AND e.recorded_at > now() - sqlc.arg(desk_overdue)::interval)))) AS desk_unanswered,
       (SELECT count(*)::int FROM op.incidents i
         WHERE i.state NOT IN ('closed', 'merged') AND 'ems_desk_called' = ANY (i.flags)
           AND NOT i.flags && ARRAY['ems_desk_seen', 'ems_desk_unanswered']
           AND EXISTS (
               SELECT 1 FROM op.incident_events e
                WHERE e.incident_id = i.id AND e.type = 'incident.flagged' AND e.payload ->> 'flag' = 'ems_desk_called'
                  AND e.recorded_at > now() - sqlc.arg(desk_overdue)::interval)) AS desk_waiting,
       (SELECT count(*)::int FROM op.follow_ups f
         WHERE f.status IN ('queued', 'awaiting_consent')) AS follow_ups_pending,
       (SELECT count(*)::int FROM op.dsr_requests d
         WHERE d.status NOT IN ('completed', 'rejected')) AS dsrs_open,
       (SELECT count(*)::int FROM op.dsr_requests d
         WHERE d.status NOT IN ('completed', 'rejected') AND d.due_at < now()) AS dsrs_overdue,
       (SELECT count(*)::int FROM op.breach_register b
         WHERE b.status <> 'closed') AS breaches_open,
       (SELECT count(*)::int FROM op.responders r
         WHERE r.status = 'active' AND (
           (r.certified_until IS NOT NULL AND r.certified_until <= now() + interval '30 days') OR
           (r.insured_until IS NOT NULL AND r.insured_until <= now() + interval '30 days')
         )) AS expiring_certifications;

-- name: ConsoleIncidentUpdatedAt :one
SELECT updated_at FROM op.incidents WHERE id = sqlc.arg(id)::uuid;

-- name: ConsoleListLocationCallbacks :many
SELECT i.id AS incident_id, i.reference, coalesce(i.severity, '')::text AS severity, i.t1
FROM op.incidents i
WHERE i.state NOT IN ('closed', 'merged') AND 'needs_location_callback' = ANY (i.flags)
ORDER BY
    CASE i.severity WHEN 'red' THEN 0 WHEN 'yellow' THEN 1 WHEN 'green' THEN 2 ELSE 3 END ASC,
    i.t1 ASC, i.id ASC
LIMIT sqlc.arg(max_rows)::int;

-- name: ConsoleListIncidents :many
SELECT i.id, i.reference, i.channel, i.state, i.version,
       coalesce(i.severity, '')::text AS severity,
       coalesce(i.logic_version, '')::text AS logic_version,
       i.t1, i.t2, i.t3, i.t4, i.t5, i.t6, i.t7,
       i.escalated, i.flags, i.merged_into,
       coalesce(i.category, '')::text AS category,
       coalesce(i.age_band, '')::text AS age_band,
       coalesce(i.ward, '')::text AS ward,
       coalesce(i.landmark, '')::text AS landmark,
       i.zone_col, i.zone_row,
       coalesce(i.location_quality, '')::text AS location_quality,
       i.last_screen,
       (SELECT count(*)::int FROM jsonb_object_keys(i.absorbed)) AS absorbed_count,
       i.updated_at
FROM op.incidents i
WHERE (sqlc.arg(include_terminal)::boolean OR i.state NOT IN ('closed', 'merged'))
ORDER BY
    CASE i.state WHEN 'closed' THEN 1 WHEN 'merged' THEN 1 ELSE 0 END ASC,
    CASE i.severity WHEN 'red' THEN 0 WHEN 'yellow' THEN 1 WHEN 'green' THEN 2 ELSE 3 END ASC,
    coalesce(i.t2, i.t1) ASC,
    i.id ASC
LIMIT sqlc.arg(max_rows)::int;

-- name: ConsoleEMSRecords :many
-- What Sauti has recorded about 912 on these incidents (ADR-0063). The request
-- that stands is the first one after the last word against it. It ends when the
-- patient arrives or the incident does, as in the messages of internal/emslink.
-- Calls have stopped when nothing followed the last one and the next is overdue.
SELECT e.incident_id,
       (count(*) FILTER (WHERE e.payload ->> 'flag' = 'ems_desk_called'))::int AS desk_calls,
       (max(e.recorded_at) FILTER (WHERE e.payload ->> 'flag' = 'ems_desk_called'))::timestamptz AS desk_last_call_at,
       (min(e.recorded_at) FILTER (WHERE e.payload ->> 'flag' = 'ems_desk_seen'))::timestamptz AS desk_confirmed_at,
       (min(e.recorded_at) FILTER (WHERE e.payload ->> 'flag' = 'ems_desk_unanswered'))::timestamptz AS desk_unanswered_at,
       (min(e.recorded_at) FILTER (
           WHERE e.payload ->> 'flag' = 'ems_ambulance_needed'
             AND i.state NOT IN ('at_facility', 'closed', 'merged')
             AND e.seq > coalesce((SELECT max(n.seq) FROM op.incident_events n
                                    WHERE n.incident_id = e.incident_id AND n.type = 'incident.flagged'
                                      AND n.payload ->> 'flag' = 'ems_ambulance_not_needed'), 0)
       ))::timestamptz AS ambulance_asked_at,
       (min(e.recorded_at) FILTER (WHERE e.payload ->> 'flag' = 'ems_phoned_in'))::timestamptz AS phoned_in_at,
       coalesce(max(e.recorded_at) FILTER (WHERE e.payload ->> 'flag' = 'ems_desk_called') <= now() - sqlc.arg(desk_overdue)::interval
                AND NOT bool_or(e.payload ->> 'flag' IN ('ems_desk_seen', 'ems_desk_unanswered')), false)::boolean AS desk_calls_stopped
FROM op.incident_events e
JOIN op.incidents i ON i.id = e.incident_id
WHERE e.incident_id = ANY(sqlc.arg(incident_ids)::uuid[]) AND e.type = 'incident.flagged'
GROUP BY e.incident_id;

-- name: ConsoleListAlertsByIncident :many
SELECT id, responder_id, role, ring, wave, sent_at, outcome, coalesce(decline_reason, '')::text AS decline_reason, responded_at
FROM op.alerts
WHERE incident_id = sqlc.arg(incident_id)::uuid
ORDER BY sent_at ASC, id ASC;

-- name: ConsoleListAssignmentsByIncident :many
SELECT role, responder_id, alert_id, accepted_at, released_at
FROM op.assignments
WHERE incident_id = sqlc.arg(incident_id)::uuid
ORDER BY accepted_at ASC, role ASC;

-- name: ConsoleListForwardsByIncident :many
SELECT f.facility_id, f.gazetteer_version, f.sent_at, f.acknowledged_at, f.timed_out_at, c.name_en, c.phone
FROM op.forwards f
JOIN op.facilities c ON c.version = f.gazetteer_version AND c.id = f.facility_id
WHERE f.incident_id = sqlc.arg(incident_id)::uuid
ORDER BY f.sent_at ASC, f.facility_id ASC;

-- name: ConsoleAcknowledgeForward :one
SELECT op.acknowledge_forward_console(sqlc.arg(incident_id)::uuid, sqlc.arg(facility_id)::text, sqlc.arg(staff_id)::uuid)::boolean AS recorded;

-- The case with this reference, open or closed, for the search.
-- name: ConsoleFindIncident :many
SELECT id FROM op.incidents WHERE reference = sqlc.arg(reference)::text;

-- Whether the caller gave another number to be called back on: the newest
-- answer to screen 8 counts, as in op.caller_contact (0019).
-- name: ConsoleCallbackGiven :one
SELECT coalesce((SELECT e.payload ->> 'value' = 'provided' FROM op.incident_events e
                  WHERE e.incident_id = sqlc.arg(incident_id)::uuid AND e.type = 'screen.answered' AND e.payload ->> 'field' = 'callback'
                  ORDER BY e.seq DESC LIMIT 1), false)::boolean AS given;

-- name: ConsoleListUnackedEscalations :many
SELECT i.id AS incident_id,
       i.reference,
       coalesce(i.severity, '')::text AS severity,
       l.seq::bigint AS seq,
       l.reasons::text[] AS reasons,
       l.roles::text[] AS roles,
       l.oldest_at::timestamptz AS oldest_at,
       coalesce(c.calls, 0)::int AS calls,
       c.last_call_at
FROM op.incidents i
LEFT JOIN op.coordinator_calls c ON c.incident_id = i.id
CROSS JOIN LATERAL (
    SELECT max(d.seq) AS seq,
           min(d.oldest_at) AS oldest_at,
           array_agg(d.reason ORDER BY d.seq) AS reasons,
           array_agg(d.role ORDER BY d.seq) AS roles
    FROM (
        SELECT DISTINCT ON (e.payload ->> 'reason', coalesce(e.payload ->> 'role', ''))
               e.payload ->> 'reason' AS reason,
               coalesce(e.payload ->> 'role', '') AS role,
               e.seq,
               min(e.recorded_at) OVER () AS oldest_at
        FROM op.incident_events e
        WHERE e.incident_id = i.id
          AND e.type = 'incident.escalated'
          AND e.seq > coalesce(c.acked_seq, 0)
        ORDER BY e.payload ->> 'reason', coalesce(e.payload ->> 'role', ''), e.seq DESC
    ) d
) l
WHERE i.state NOT IN ('closed', 'merged') AND l.seq IS NOT NULL
ORDER BY op.coordinator_rank(i.severity, i.danger) ASC, l.oldest_at ASC;

-- name: ConsoleDispatchControl :one
SELECT suspended, reason, staff_id, changed_at
FROM op.dispatch_control
LIMIT 1;

-- name: ConsoleListControlLog :many
SELECT id, recorded_at, action, reason, staff_id, failures, window_size
FROM op.dispatch_control_log
ORDER BY recorded_at DESC, id DESC
LIMIT sqlc.arg(max_rows)::int;

-- name: ConsoleListRevealLog :many
SELECT rl.id, rl.incident_id, i.reference, rl.staff_id, rl.reason, rl.number, rl.revealed_at
FROM op.reveal_log rl
JOIN op.incidents i ON i.id = rl.incident_id
ORDER BY rl.revealed_at DESC, rl.id DESC
LIMIT sqlc.arg(max_rows)::int;

-- name: ConsoleListResponders :many
SELECT r.id, r.role, r.ward, r.stage, r.certified_at, r.certified_until,
       r.insured_until, r.kit_ok, r.research_consent, r.status,
       r.skills, r.scope_of_practice, r.cadre_affiliation,
       lower(a.period)::timestamptz AS available_from,
       upper(a.period)::timestamptz AS available_until
FROM op.responders r
LEFT JOIN LATERAL (
    SELECT v.period FROM op.availability v
    WHERE v.responder_id = r.id
    ORDER BY (v.period @> now()) DESC, lower(v.period) DESC
    LIMIT 1
) a ON true
ORDER BY r.role ASC, r.ward ASC, r.id ASC;

-- name: ConsoleGetResponderByID :one
SELECT r.id, r.role, r.ward, r.stage, r.certified_at, r.certified_until,
       r.insured_until, r.kit_ok, r.research_consent, r.status,
       r.skills, r.scope_of_practice, r.cadre_affiliation,
       lower(a.period)::timestamptz AS available_from,
       upper(a.period)::timestamptz AS available_until
FROM op.responders r
LEFT JOIN LATERAL (
    SELECT v.period FROM op.availability v
    WHERE v.responder_id = r.id
    ORDER BY (v.period @> now()) DESC, lower(v.period) DESC
    LIMIT 1
) a ON true
WHERE r.id = sqlc.arg(id)::uuid;

-- name: ConsoleSetResponderGates :exec
SELECT op.set_responder_gates_console(
    sqlc.arg(id)::uuid, sqlc.narg(certified_at)::timestamptz, sqlc.narg(insured_until)::timestamptz,
    sqlc.arg(kit_ok)::boolean, sqlc.arg(status)::text, sqlc.arg(staff_id)::uuid
);

-- name: ConsoleSetResponderQualifications :exec
SELECT op.set_responder_qualifications_console(
    sqlc.arg(id)::uuid, sqlc.narg(certified_until)::timestamptz, sqlc.arg(skills)::text[],
    sqlc.arg(scope_of_practice)::text, sqlc.arg(cadre_affiliation)::text, sqlc.arg(staff_id)::uuid
);

-- name: ConsoleSetResponderAvailability :one
SELECT r.period_from::timestamptz AS period_from, r.period_until::timestamptz AS period_until
FROM op.set_responder_availability_console(
    sqlc.arg(id)::uuid, sqlc.arg(available)::boolean, sqlc.arg(staff_id)::uuid
) AS r(period_from, period_until);

-- name: ConsoleSplitIncidentChecked :exec
SELECT op.split_incident_checked(
    sqlc.arg(survivor_id)::uuid, sqlc.arg(member_id)::uuid,
    sqlc.arg(expected_merge_seq)::bigint, sqlc.arg(staff_id)::uuid
);

-- name: ConsoleCloseIncident :one
SELECT op.close_incident_console(
    sqlc.arg(incident_id)::uuid, sqlc.arg(reason)::text, sqlc.arg(staff_id)::uuid
)::text AS state;

-- name: ConsoleRecordPhonedIn :exec
SELECT op.record_phoned_in(sqlc.arg(incident_id)::uuid, sqlc.arg(staff_id)::uuid);

-- name: ConsoleRevealCallerPhone :one
SELECT r.source::text AS source, r.row_id::uuid AS row_id, r.phone_ct::bytea AS phone_ct,
       r.phone_key_id::text AS phone_key_id, r.revealed_at::timestamptz AS revealed_at
FROM op.reveal_caller_phone(
    sqlc.arg(incident_id)::uuid, sqlc.arg(number)::text, sqlc.arg(reason)::text, sqlc.arg(staff_id)::uuid
) AS r(source, row_id, phone_ct, phone_key_id, revealed_at);

-- name: ConsoleAcknowledgeEscalation :exec
SELECT op.acknowledge_escalation_console(
    sqlc.arg(incident_id)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(staff_id)::uuid
);

-- name: ConsoleListFollowUps :many
SELECT f.incident_id, i.reference, coalesce(i.severity, '')::text AS severity,
       coalesce(i.category, '')::text AS category, i.t1,
       f.consent_status, coalesce(f.waiver_reason, '')::text AS waiver_reason,
       f.status, f.attempt_count, f.late_contact, f.outcome_code,
       f.last_attempt_at, f.next_attempt_at, f.updated_by, f.updated_at
FROM op.follow_ups f
JOIN op.incidents i ON i.id = f.incident_id
ORDER BY
    CASE WHEN f.status IN ('queued', 'awaiting_consent') THEN 0 ELSE 1 END ASC,
    f.updated_at DESC, f.incident_id ASC
LIMIT sqlc.arg(max_rows)::int;

-- name: ConsoleUpsertFollowUpConsent :one
SELECT incident_id, consent_status, waiver_reason, status, attempt_count,
       late_contact, outcome_code, last_attempt_at, next_attempt_at, updated_by, updated_at
FROM op.upsert_followup_consent(
    sqlc.arg(incident_id)::uuid, sqlc.arg(consent_status)::text,
    sqlc.narg(waiver_reason)::text, sqlc.arg(staff_id)::uuid
);

-- name: ConsoleRecordFollowUpAttempt :one
SELECT incident_id, consent_status, waiver_reason, status, attempt_count,
       late_contact, outcome_code, last_attempt_at, next_attempt_at, updated_by, updated_at
FROM op.record_followup_attempt(
    sqlc.arg(incident_id)::uuid, sqlc.arg(outcome)::text,
    sqlc.arg(outcome_code)::text, sqlc.arg(staff_id)::uuid
);

-- name: ConsoleListDSRs :many
SELECT id, request_type, status, incident_id, subject_ref, resolution_code,
       received_at, due_at, resolved_at, staff_id, updated_at
FROM op.dsr_requests
ORDER BY
    CASE status WHEN 'completed' THEN 1 WHEN 'rejected' THEN 1 ELSE 0 END ASC,
    due_at ASC, id ASC
LIMIT sqlc.arg(max_rows)::int;

-- name: ConsoleCreateDSR :one
SELECT id, request_type, status, incident_id, subject_ref, resolution_code,
       received_at, due_at, resolved_at, staff_id, updated_at
FROM op.create_dsr_request(
    sqlc.arg(request_type)::text, sqlc.narg(incident_id)::uuid,
    sqlc.arg(subject_ref)::text, sqlc.arg(staff_id)::uuid
);

-- name: ConsoleAdvanceDSR :one
SELECT id, request_type, status, incident_id, subject_ref, resolution_code,
       received_at, due_at, resolved_at, staff_id, updated_at
FROM op.advance_dsr_request(
    sqlc.arg(id)::uuid, sqlc.arg(status)::text,
    sqlc.arg(resolution_code)::text, sqlc.arg(staff_id)::uuid
);

-- name: ConsoleListBreaches :many
SELECT id, summary_code, severity, status, detected_at, due_immediate,
       due_24h, due_48h, due_72h, due_7d,
       contained_at, notified_authority_at, notified_subjects_at, closed_at,
       owner_staff_id, updated_at, pdpo_form7_ref, subject_notice_directive
FROM op.breach_register
ORDER BY
    CASE status WHEN 'closed' THEN 1 ELSE 0 END ASC,
    due_24h ASC, id ASC
LIMIT sqlc.arg(max_rows)::int;

-- name: ConsoleRecordBreach :one
SELECT id, summary_code, severity, status, detected_at, due_immediate,
       due_24h, due_48h, due_72h, due_7d,
       contained_at, notified_authority_at, notified_subjects_at, closed_at,
       owner_staff_id, updated_at, pdpo_form7_ref, subject_notice_directive
FROM op.record_breach(
    sqlc.arg(summary_code)::text, sqlc.arg(severity)::text, sqlc.arg(staff_id)::uuid
);

-- name: ConsoleUpdateBreachStage :one
SELECT id, summary_code, severity, status, detected_at, due_immediate,
       due_24h, due_48h, due_72h, due_7d,
       contained_at, notified_authority_at, notified_subjects_at, closed_at,
       owner_staff_id, updated_at, pdpo_form7_ref, subject_notice_directive
FROM op.update_breach_stage_v2(
    sqlc.arg(id)::uuid, sqlc.arg(status)::text,
    sqlc.arg(pdpo_form7_ref)::text, sqlc.arg(subject_notice_directive)::text,
    sqlc.arg(staff_id)::uuid
);

-- name: ConsoleUpsertSession :exec
SELECT op.upsert_console_session_v2(
    sqlc.arg(id_hash)::bytea, sqlc.arg(staff_id)::uuid, sqlc.arg(role)::text,
    sqlc.arg(display_name)::text, sqlc.arg(subject)::text, sqlc.arg(sid)::text,
    sqlc.arg(dpop_jkt)::text, sqlc.arg(auth_time)::timestamptz, sqlc.arg(acr)::text,
    sqlc.arg(amr)::text[], sqlc.arg(expires_at)::timestamptz, sqlc.arg(idle_expires_at)::timestamptz,
    sqlc.narg(began_at)::timestamptz
);

-- name: ConsoleLookupSession :many
SELECT s.staff_id::uuid AS staff_id, s.role::text AS role,
       s.display_name::text AS display_name, s.subject::text AS subject,
       s.sid::text AS sid, s.dpop_jkt::text AS dpop_jkt,
       s.auth_time::timestamptz AS auth_time, s.acr::text AS acr,
       s.amr::text[] AS amr, s.expires_at::timestamptz AS expires_at,
       s.idle_expires_at::timestamptz AS idle_expires_at
FROM op.lookup_console_session_v2(
    sqlc.arg(id_hash)::bytea, sqlc.arg(touch)::boolean, sqlc.arg(idle_seconds)::int
) AS s(staff_id, role, display_name, subject, sid, dpop_jkt, auth_time, acr, amr, expires_at, idle_expires_at);

-- name: ConsoleDeleteSession :exec
SELECT op.delete_console_session(sqlc.arg(id_hash)::bytea);

-- name: ConsoleRevokeSessionsBySID :one
SELECT op.revoke_console_sessions_by_sid(sqlc.arg(sid)::text)::int AS revoked;

-- name: ConsoleRevokeSessionsBySubject :one
SELECT op.revoke_console_sessions_by_subject(sqlc.arg(subject)::text)::int AS revoked;

-- name: ConsolePutPendingAuth :exec
SELECT op.put_console_pending_auth(
    sqlc.arg(state_hash)::bytea, sqlc.arg(nonce)::text, sqlc.arg(verifier)::text,
    sqlc.arg(binding_hash)::bytea, sqlc.arg(expires_at)::timestamptz, sqlc.arg(max_rows)::int
);

-- name: ConsoleConsumePendingAuth :many
SELECT p.nonce::text AS nonce, p.verifier::text AS verifier,
       p.binding_hash::bytea AS binding_hash, p.expires_at::timestamptz AS expires_at
FROM op.consume_console_pending_auth(sqlc.arg(state_hash)::bytea)
    AS p(nonce, verifier, binding_hash, expires_at);

-- name: ConsoleOpenPendingAuths :many
SELECT h::bytea AS state_hash FROM op.open_console_pending_auths(sqlc.arg(state_hashes)::bytea[]) AS h;

-- name: ConsoleApplyBackchannelLogout :one
SELECT r.recorded::boolean AS recorded, r.revoked_count::int AS revoked_count
FROM op.apply_console_backchannel_logout(
    sqlc.arg(issuer)::text, sqlc.arg(jti)::text,
    sqlc.arg(sid)::text, sqlc.arg(subject)::text,
    sqlc.arg(expires_at)::timestamptz
) AS r(recorded, revoked_count);

-- name: ConsoleListHubs :many
SELECT id, hub_code, name_en, name_lg, phone, active
FROM op.dispatch_hubs
WHERE version = sqlc.arg(version)::text
ORDER BY list_order ASC;

-- name: ConsoleListWards :many
SELECT id, name_en, name_lg, centre_col, centre_row, dhis2_orgunit_id, coalesce(dispatch_hub_id, '')::text AS dispatch_hub_id
FROM op.wards
WHERE version = sqlc.arg(version)::text
ORDER BY menu_order ASC;

-- name: ConsoleListFacilities :many
SELECT id, name_en, name_lg, lat, lon, zone_col, zone_row, phone, forwarding_enabled,
       mfl_code, dhis2_orgunit_id, facility_level, capabilities, operating_hours
FROM op.facilities
WHERE version = sqlc.arg(version)::text
ORDER BY list_order ASC;

-- name: ConsoleListLandmarks :many
SELECT id, ward_id, name_en, name_lg, lat, lon, zone_col, zone_row, menu
FROM op.landmarks
WHERE version = sqlc.arg(version)::text
ORDER BY list_order ASC;

-- name: ConsoleLatestGazetteer :many
SELECT v.version, v.status
FROM op.config_versions c
JOIN op.gazetteer_versions v ON v.version = c.version
WHERE c.kind = 'gazetteer'
ORDER BY c.effective_from DESC, c.version DESC
LIMIT 1;
