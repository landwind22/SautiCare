-- What an answered call must know (ADR-0069; UX audit F-24, F-30, F-35).

-- 1. The answer that an alert already has, in the words of op.accept_alert, or
--    NULL while an acceptance still counts. Both functions below read it, so a
--    call never says an alert as live that key 1 would refuse, or the reverse.
--    A stand-down has no word of its own there: the responder is not needed
--    ('closed'). An acceptance that was released since is over too.
CREATE FUNCTION op.alert_settled(p_alert uuid) RETURNS text
LANGUAGE sql STABLE
SET search_path = op, pg_temp
AS $$
    SELECT CASE WHEN a.outcome = 'declined' THEN 'declined'
                WHEN a.outcome = 'accepted' AND i.state NOT IN ('closed', 'merged')
                     AND EXISTS (SELECT 1 FROM op.assignments s WHERE s.alert_id = a.id AND s.released_at IS NULL) THEN 'accepted'
                WHEN a.outcome = 'accepted' OR i.state NOT IN ('dispatching', 'assigned', 'on_scene') THEN 'closed'
                WHEN EXISTS (SELECT 1 FROM op.assignments s
                              WHERE s.incident_id = a.incident_id AND s.role = a.role AND s.released_at IS NULL) THEN 'already_taken'
                WHEN a.outcome = 'stood_down' THEN 'closed'
           END
      FROM op.alerts a JOIN op.incidents i ON i.id = a.incident_id
     WHERE a.id = p_alert
$$;
REVOKE ALL ON FUNCTION op.alert_settled(uuid) FROM PUBLIC;

--    A decline stands (F-24). op.accept_alert took an acceptance of an alert
--    that the same responder had declined, and cleared the reason they gave: a
--    voice call answered after a decline by USSD said the alert as if it were
--    live, and 1 overturned the decline. It also took one of an alert that was
--    stood down because its responder is needed nearer. It now answers
--    op.alert_settled and changes nothing. A late acceptance of a lapsed alert
--    still counts (0041, F-26). Everything else is as in 0044.
CREATE OR REPLACE FUNCTION op.accept_alert(p_alert uuid, p_responder uuid)
RETURNS TABLE (result text, incident_id uuid, role text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
#variable_conflict use_column
DECLARE
    v_l  record;
    v_a  op.alerts%ROWTYPE;
    v_r  op.responders%ROWTYPE;
    v_ev record;
    v_settled text;
BEGIN
    SELECT * INTO v_l FROM op.lock_alert(p_alert);
    v_a := v_l.a;
    IF v_a.responder_id <> p_responder THEN
        RAISE EXCEPTION 'alert % belongs to another responder', p_alert USING ERRCODE = 'SA403';
    END IF;
    SELECT * INTO v_r FROM op.responders r WHERE r.id = p_responder FOR NO KEY UPDATE;
    v_settled := op.alert_settled(v_a.id); -- read under the locks above
    IF v_settled IS NOT NULL THEN
        RETURN QUERY SELECT v_settled, v_a.incident_id, v_a.role;
        RETURN;
    END IF;
    IF v_r.certified_until IS NOT NULL AND v_r.certified_until <= clock_timestamp() THEN
        RETURN QUERY SELECT 'ineligible'::text, v_a.incident_id, v_a.role;
        RETURN;
    END IF;
    IF EXISTS (SELECT 1 FROM op.assignments s JOIN op.incidents i ON i.id = s.incident_id
                WHERE s.responder_id = p_responder AND s.released_at IS NULL AND i.state NOT IN ('closed', 'merged')) THEN
        RETURN QUERY SELECT 'already_assigned'::text, v_a.incident_id, v_a.role;
        RETURN;
    END IF;
    SELECT * INTO v_ev FROM op.append_event_core(v_a.incident_id, NULL, 'responder.accepted',
        jsonb_build_object('alert', v_a.id, 'responder', v_a.responder_id, 'role', v_a.role),
        'responder', NULL, 'accept:' || v_a.id, v_a.logic_version);
    UPDATE op.alerts x SET outcome = 'accepted', decline_reason = NULL,
                           responded_at = v_ev.recorded_at, closed_at = v_ev.recorded_at
     WHERE x.id = v_a.id;
    INSERT INTO op.assignments (incident_id, role, responder_id, alert_id, accepted_at)
    VALUES (v_a.incident_id, v_a.role, v_a.responder_id, v_a.id, v_ev.recorded_at);
    PERFORM op.wake_dispatch(v_a.incident_id);
    RETURN QUERY SELECT 'accepted'::text, v_a.incident_id, v_a.role;
END
$$;

-- 2. Whether a voice alert was answered (F-30). 'sent' says only that the call
--    was placed: a phone nobody picked up looked the same as one answered in
--    silence. Nothing rings again because of it; that is the PI's decision.
ALTER TABLE op.alert_attempts
    ADD COLUMN answered_at timestamptz CHECK (answered_at IS NULL OR channel = 'voice');

-- ivr-controller calls this when a responder picks up. It records the first
-- answer and returns the alert. If the alert has its answer already, the call
-- says that, not a live alert (F-24).
CREATE FUNCTION op.voice_attempt_answered(p_attempt uuid)
RETURNS TABLE (alert_id uuid, incident_id uuid, responder_id uuid, role text, settled text, reference text, severity text,
               category text, ward text, landmark text, language text)
LANGUAGE sql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
    WITH answered AS (
        UPDATE op.alert_attempts x SET answered_at = coalesce(x.answered_at, clock_timestamp())
         WHERE x.id = p_attempt AND x.channel = 'voice'
        RETURNING x.alert_id)
    SELECT a.id, a.incident_id, a.responder_id, a.role, op.alert_settled(a.id),
           i.reference, i.severity, i.category, i.ward, i.landmark, i.language
      FROM answered t JOIN op.alerts a ON a.id = t.alert_id JOIN op.incidents i ON i.id = a.incident_id
$$;
REVOKE ALL ON FUNCTION op.voice_attempt_answered(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.voice_attempt_answered(uuid) TO op_ivr;

-- 3. The masked bridge speaks the caller's language (F-35): the one they chose
--    in their own report, also when that report was merged into another; else
--    the incident's. The return type changes, so the function is dropped and
--    created (as 0041 does); its grant is restored below. The rows and their
--    order are those of 0025.
DROP FUNCTION op.bridge_targets_for_caller(bytea[]);

CREATE FUNCTION op.bridge_targets_for_caller(p_macs bytea[])
RETURNS TABLE (incident_id uuid, reference text, role text, responder_id uuid, language text)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
    SELECT s.incident_id, i.reference, s.role, s.responder_id, coalesce(own.language, i.language)
      FROM op.assignments s JOIN op.incidents i ON i.id = s.incident_id
      CROSS JOIN LATERAL (
            SELECT m.language FROM op.sessions x JOIN op.incidents m ON m.id = x.incident_id
             WHERE x.phone_mac = ANY (p_macs) AND (m.id = i.id OR m.merged_into = i.id)
             ORDER BY x.started_at DESC
             LIMIT 1) own
     WHERE s.released_at IS NULL AND i.state NOT IN ('closed', 'merged')
     ORDER BY s.accepted_at DESC
$$;

REVOKE ALL ON FUNCTION op.bridge_targets_for_caller(bytea[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.bridge_targets_for_caller(bytea[]) TO op_ivr;
