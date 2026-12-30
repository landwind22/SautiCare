-- A repeated USSD callback means the same thing (audit of 30 December 2026).
--
-- A telephone network may send one callback more than once. The responder menu
-- works out what a key press means from what is stored, so after the first
-- callback the second one meant something else:
--
--  * "Arrived" sent three times recorded responder.arrived, responder.departed
--    and responder.at_facility. The last one releases the responder, who was
--    still with the patient, and T6 and T7 keep their first value for ever;
--  * the answer to a repeated "Accept" was the field menu, without the place to
--    go to.
--
-- A session now sees what its responder had recorded by its first screen,
-- whichever session recorded more since. It keeps the version of the case that
-- the screen was made from. A version is the seq of the newest event, and both
-- change under the lock of the case, so an event is either in it or after it,
-- also one that was being stored at that moment:
--
--  * seen_version is new. internal/respond leaves out the statuses after it;
--  * assigned stays true when the responder's own status released them after it;
--  * accepted_in_session is new: the alert was accepted after it, so "1" still
--    means the acceptance. op.accept_alert answers it again and writes nothing.
--
-- And each session has one key for its status (idemKey in internal/respond/ussd.go),
-- not one for each step. The return type changes, so the function is dropped and
-- created, as 0041 did; its grant is restored below. Everything else is as in
-- 0041.

-- NULL: the session has no alert, or began before this migration. The menu then
-- shows the case as it is.
ALTER TABLE op.responder_menu_pins ADD COLUMN seen_version bigint;

DROP FUNCTION op.responder_menu_alert(bytea, uuid);

CREATE FUNCTION op.responder_menu_alert(p_session bytea, p_responder uuid)
RETURNS TABLE (alert_id uuid, incident_id uuid, role text, outcome text, reference text, severity text, category text,
               ward text, landmark text, language text, assigned boolean, actionable boolean,
               accepted_in_session boolean, seen_version bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
#variable_conflict use_column
DECLARE
    v_alert uuid;
    v_seen  bigint;
BEGIN
    SELECT p.alert_id, p.seen_version INTO v_alert, v_seen FROM op.responder_menu_pins p
     WHERE p.session_key = p_session AND p.responder_id = p_responder;
    IF NOT FOUND THEN
        DELETE FROM op.responder_menu_pins p WHERE p.pinned_at < clock_timestamp() - interval '1 hour';
        SELECT s.alert_id INTO v_alert FROM op.assignments s JOIN op.incidents i ON i.id = s.incident_id
         WHERE s.responder_id = p_responder AND s.released_at IS NULL AND i.state NOT IN ('closed', 'merged')
         ORDER BY s.accepted_at DESC LIMIT 1;
        IF v_alert IS NULL THEN
            SELECT a.id INTO v_alert FROM op.alerts a
             WHERE a.responder_id = p_responder AND a.outcome = 'pending' AND a.sent_at > clock_timestamp() - interval '1 hour'
             ORDER BY a.sent_at DESC LIMIT 1;
        END IF;
        IF v_alert IS NULL THEN
            SELECT a.id INTO v_alert FROM op.alerts a JOIN op.incidents i ON i.id = a.incident_id
             WHERE a.responder_id = p_responder AND a.outcome = 'no_response'
               AND a.sent_at > clock_timestamp() - interval '1 hour'
               AND i.state IN ('dispatching', 'assigned', 'on_scene')
               AND NOT EXISTS (SELECT 1 FROM op.assignments s
                                WHERE s.incident_id = a.incident_id AND s.role = a.role AND s.released_at IS NULL)
             ORDER BY a.sent_at DESC LIMIT 1;
        END IF;
        IF v_alert IS NULL THEN
            SELECT a.id INTO v_alert FROM op.alerts a
             WHERE a.responder_id = p_responder AND a.sent_at > clock_timestamp() - interval '1 hour'
             ORDER BY a.sent_at DESC LIMIT 1;
        END IF;
        INSERT INTO op.responder_menu_pins (session_key, responder_id, alert_id, seen_version)
        VALUES (p_session, p_responder, v_alert,
                (SELECT i.version FROM op.incidents i JOIN op.alerts a ON a.incident_id = i.id WHERE a.id = v_alert))
        ON CONFLICT (session_key, responder_id) DO NOTHING;
        -- A concurrent first callback may have pinned first: its pin stands.
        v_alert := NULL;
        SELECT p.alert_id, p.seen_version INTO v_alert, v_seen FROM op.responder_menu_pins p
         WHERE p.session_key = p_session AND p.responder_id = p_responder;
    END IF;
    RETURN QUERY
    SELECT a.id, a.incident_id, a.role, a.outcome, i.reference, i.severity, i.category, i.ward, i.landmark, i.language,
           (i.state NOT IN ('closed', 'merged') AND EXISTS (
                SELECT 1 FROM op.assignments s
                 WHERE s.alert_id = a.id
                   AND (s.released_at IS NULL
                        OR EXISTS (SELECT 1 FROM op.incident_events e
                                    WHERE e.incident_id = a.incident_id AND e.type = 'responder.at_facility'
                                      AND e.payload->>'responder' = p_responder::text AND e.seq > v_seen)))),
           (a.outcome = 'no_response' AND i.state IN ('dispatching', 'assigned', 'on_scene')
            AND NOT EXISTS (SELECT 1 FROM op.assignments s
                             WHERE s.incident_id = a.incident_id AND s.role = a.role AND s.released_at IS NULL)),
           EXISTS (SELECT 1 FROM op.assignments s
                     JOIN op.incident_events e ON e.incident_id = s.incident_id AND e.type = 'responder.accepted'
                      AND e.payload->>'alert' = s.alert_id::text
                    WHERE s.alert_id = a.id AND s.released_at IS NULL AND e.seq > v_seen),
           coalesce(v_seen, i.version)
      FROM op.alerts a JOIN op.incidents i ON i.id = a.incident_id
     WHERE a.id = v_alert AND a.responder_id = p_responder;
END
$$;

REVOKE ALL ON FUNCTION op.responder_menu_alert(bytea, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.responder_menu_alert(bytea, uuid) TO op_intake;

-- A session's own key no longer matches the key of another session. Two sessions of
-- one responder that sent the same status at the same moment both found no event,
-- and the second one stored it again, or was refused. The lock comes before that
-- look now. Everything else is as in 0048.
CREATE OR REPLACE FUNCTION op.record_field_status(
    p_incident uuid, p_responder uuid, p_status text, p_facility text, p_idem text
) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
DECLARE
    v_role     text;
    v_type     text;
    v_payload  jsonb;
    v_logic    text;
    v_state    text;
    v_arrived  boolean;
    v_departed boolean;
BEGIN
    IF p_status NOT IN ('arrived', 'departed', 'at_facility') THEN
        PERFORM op.reject('field status is arrived, departed or at_facility');
    END IF;
    IF p_idem IS NULL OR p_idem = '' THEN
        PERFORM op.reject('field status requires an idempotency key');
    END IF;
    SELECT a.role INTO v_role
      FROM op.assignments a
     WHERE a.incident_id = p_incident AND a.responder_id = p_responder
     ORDER BY a.accepted_at DESC
     LIMIT 1;
    IF v_role IS NULL THEN
        RAISE EXCEPTION 'responder % is not assigned to incident %', p_responder, p_incident
            USING ERRCODE = 'SA422';
    END IF;
    IF v_role = 'vht' AND p_status <> 'arrived' THEN
        PERFORM op.reject('a VHT records arrival only');
    END IF;
    -- Lock first: a second session of the same responder waits here, then finds the event.
    SELECT i.state, i.logic_version INTO v_state, v_logic FROM op.incidents i WHERE i.id = p_incident FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'unknown incident %', p_incident USING ERRCODE = 'SA404';
    END IF;
    IF v_state IN ('closed', 'merged') THEN
        PERFORM op.reject('field status on a closed or merged incident');
    END IF;
    v_type := CASE p_status
        WHEN 'arrived' THEN 'responder.arrived'
        WHEN 'departed' THEN 'responder.departed'
        ELSE 'responder.at_facility'
    END;
    -- A retried callback after the first write returns the current state.
    IF EXISTS (
        SELECT 1 FROM op.incident_events e
         WHERE e.incident_id = p_incident
           AND e.type = v_type
           AND e.payload->>'responder' = p_responder::text
    ) THEN
        RETURN v_state;
    END IF;
    SELECT EXISTS (
        SELECT 1 FROM op.incident_events e
         WHERE e.incident_id = p_incident AND e.type = 'responder.arrived'
           AND e.payload->>'responder' = p_responder::text
    ) INTO v_arrived;
    SELECT EXISTS (
        SELECT 1 FROM op.incident_events e
         WHERE e.incident_id = p_incident AND e.type = 'responder.departed'
           AND e.payload->>'responder' = p_responder::text
    ) INTO v_departed;
    IF p_status = 'departed' AND NOT v_arrived THEN
        PERFORM op.reject('departed requires arrived first');
    END IF;
    IF p_status = 'at_facility' AND NOT v_departed THEN
        PERFORM op.reject('at_facility requires departed first');
    END IF;
    IF p_status = 'at_facility' THEN
        IF coalesce(trim(p_facility), '') = '' THEN
            PERFORM op.reject('at_facility requires a facility code');
        END IF;
        v_payload := jsonb_build_object('facility', trim(p_facility), 'role', v_role, 'responder', p_responder);
    ELSE
        v_payload := jsonb_build_object('role', v_role, 'responder', p_responder);
    END IF;
    SELECT e.new_state INTO v_state
      FROM op.append_incident_event(p_incident, 0, v_type, v_payload, 'system', NULL, p_idem, v_logic) e;
    RETURN v_state;
END
$$;
