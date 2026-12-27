-- Gaps found by the review of 27 December 2026 (ADR-0068).
--
-- 1. A call never merges into a case that is already under way to care. Until
--    now the merge candidates were every open incident, so a second emergency
--    of the same category, a street away and within 15 minutes, joined a case
--    whose patient had already left: nobody was sent, and the second caller
--    heard that help was coming. A candidate is now an incident whose patient
--    is still waiting: dispatching, assigned or on_scene.
DROP INDEX op.incidents_dedup;
CREATE INDEX incidents_dedup ON op.incidents (category, t1)
    WHERE t2 IS NOT NULL AND state IN ('dispatching', 'assigned', 'on_scene');

CREATE OR REPLACE FUNCTION op.dedup_candidates(p_category text, p_col int, p_row int, p_dist int, p_t1 timestamptz,
                                    p_window_seconds int, p_id uuid)
RETURNS TABLE (id uuid, category text, zone_col int, zone_row int, location_quality text, severity text,
               escalated boolean, t1 timestamptz, t2 timestamptz)
LANGUAGE sql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
    SELECT i.id, i.category, i.zone_col, i.zone_row, i.location_quality, i.severity, i.escalated, i.t1, i.t2
      FROM op.incidents i
     WHERE i.category = p_category AND i.t2 IS NOT NULL AND i.state IN ('dispatching', 'assigned', 'on_scene')
       AND i.zone_col BETWEEN p_col - p_dist AND p_col + p_dist
       AND i.zone_row BETWEEN p_row - p_dist AND p_row + p_dist
       AND i.t1 BETWEEN p_t1 - p_window_seconds * interval '1 second' AND p_t1 + p_window_seconds * interval '1 second'
       AND i.id <> p_id
       FOR SHARE
$$;

-- MostReportsFromOneNumber reads the last hour's sessions every sweep.
CREATE INDEX sessions_started_at ON op.sessions (started_at) WHERE phone_mac IS NOT NULL;

-- A caller's number and the sessions of a report are read by incident, on every
-- text to a caller; without this each read went through the whole table.
CREATE INDEX sessions_incident ON op.sessions (incident_id);

-- 2. The coordinator hears the most dangerous case first. An incident with no
--    severity yet (the caller stopped answering) counted as red, so a queue of
--    dropped calls stood in front of a red case nobody had accepted. The order
--    is now: red, or a danger sign reported; then no severity yet; then
--    yellow; then green; within each, first the one that nobody has
--    acknowledged for the longest.
CREATE FUNCTION op.coordinator_rank(p_severity text, p_danger text) RETURNS int
LANGUAGE sql IMMUTABLE PARALLEL SAFE
SET search_path = op, pg_temp
AS $$
    SELECT CASE WHEN p_severity = 'red' OR (p_severity IS NULL AND p_danger = 'yes') THEN 0
                WHEN p_severity IS NULL THEN 1
                WHEN p_severity = 'yellow' THEN 2
                ELSE 3 END
$$;
REVOKE ALL ON FUNCTION op.coordinator_rank(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.coordinator_rank(text, text) TO op_readonly, op_console;

CREATE OR REPLACE FUNCTION op.claim_coordinator_calls(p_retry interval, p_limit int)
RETURNS TABLE (incident_id uuid, seq bigint, reasons text[], roles text[], reference text, calls int, severity text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
#variable_conflict use_column
DECLARE
    r       record;
    v_calls int;
BEGIN
    FOR r IN
        SELECT i.id AS inc, l.seq AS s, l.reasons AS why, l.roles AS rl, i.reference AS ref, i.severity AS sev
          FROM op.incidents i
          LEFT JOIN op.coordinator_calls c ON c.incident_id = i.id
          CROSS JOIN LATERAL (
              SELECT max(d.seq) AS seq, min(d.oldest_at) AS oldest_at,
                     array_agg(d.reason ORDER BY d.seq) AS reasons, array_agg(d.role ORDER BY d.seq) AS roles
                FROM (SELECT DISTINCT ON (e.payload ->> 'reason', coalesce(e.payload ->> 'role', ''))
                             e.payload ->> 'reason' AS reason, coalesce(e.payload ->> 'role', '') AS role, e.seq,
                             min(e.recorded_at) OVER () AS oldest_at
                        FROM op.incident_events e
                       WHERE e.incident_id = i.id AND e.type = 'incident.escalated' AND e.seq > coalesce(c.acked_seq, 0)
                       ORDER BY e.payload ->> 'reason', coalesce(e.payload ->> 'role', ''), e.seq DESC) d) l
         WHERE i.state NOT IN ('closed', 'merged')
           AND l.seq IS NOT NULL
           AND (c.last_call_at IS NULL OR c.last_call_at < clock_timestamp() - p_retry)
         ORDER BY op.coordinator_rank(i.severity, i.danger), l.oldest_at
         LIMIT p_limit
    LOOP
        INSERT INTO op.coordinator_calls AS cc (incident_id, calls, last_call_at) VALUES (r.inc, 1, clock_timestamp())
        ON CONFLICT (incident_id) DO UPDATE SET calls = cc.calls + 1, last_call_at = clock_timestamp()
        RETURNING cc.calls INTO v_calls;
        incident_id := r.inc;
        seq := r.s;
        reasons := r.why;
        roles := r.rl;
        reference := r.ref;
        calls := v_calls;
        severity := coalesce(r.sev, '');
        RETURN NEXT;
    END LOOP;
END
$$;

-- 3. A second suspension is told to a coordinator again. The escalation was
--    recorded once per incident for ever, so a case still open from an earlier
--    suspension was silently held by the next one. Within one suspension the
--    key stays the one intake uses, so the two still record a single event;
--    a later suspension adds its own time to the key.
CREATE OR REPLACE FUNCTION op.dispatch_escalate(p_incident uuid, p_reason text, p_role text, p_logic_version text) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
DECLARE
    v_ev    record;
    v_key   text := 'escalate:' || p_reason || ':' || coalesce(p_role, '-');
    v_since timestamptz;
BEGIN
    IF p_reason = 'dispatch_suspended' THEN
        SELECT max(l.recorded_at) INTO v_since FROM op.dispatch_control_log l WHERE l.action = 'suspended';
        IF EXISTS (SELECT 1 FROM op.incident_events e
                    WHERE e.incident_id = p_incident AND e.type = 'incident.escalated'
                      AND e.payload ->> 'reason' = p_reason AND e.recorded_at < v_since) THEN
            v_key := v_key || ':' || (extract(epoch FROM v_since) * 1000000)::bigint;
        END IF;
    END IF;
    SELECT * INTO v_ev FROM op.append_event_core(p_incident, NULL, 'incident.escalated',
        CASE WHEN p_role IS NULL THEN jsonb_build_object('reason', p_reason)
             ELSE jsonb_build_object('reason', p_reason, 'role', p_role) END,
        'system', NULL, v_key, p_logic_version);
    RETURN NOT v_ev.duplicate;
END
$$;

-- 4. A new outbound leader escalates the incident of a bridge call that the
--    last one left behind.
GRANT SELECT (id, incident_id, answered_at, ended_at) ON op.bridge_calls TO op_ivr;
