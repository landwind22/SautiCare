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
-- internal/respond now gives each session one key for its status, and reads
-- the statuses without that one. This function gives it the rest of the view
-- from before the session's own answer:
--
--  * assigned stays true for a session whose own status released the
--    responder;
--  * accepted_in_session is new: the alert was accepted after the session's
--    first screen, so "1" still means the acceptance. op.accept_alert answers
--    it again and writes nothing.
--
-- The key is written by idemKey in internal/respond/ussd.go. No table and no
-- column is added. The return type changes, so the function is dropped and
-- created, as 0041 did; its grant is restored below. Everything else is as in
-- 0041.

DROP FUNCTION op.responder_menu_alert(bytea, uuid);

CREATE FUNCTION op.responder_menu_alert(p_session bytea, p_responder uuid)
RETURNS TABLE (alert_id uuid, incident_id uuid, role text, outcome text, reference text, severity text, category text,
               ward text, landmark text, language text, assigned boolean, actionable boolean,
               accepted_in_session boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
#variable_conflict use_column
DECLARE
    v_alert  uuid;
    v_pinned boolean := false;
BEGIN
    SELECT p.alert_id, true INTO v_alert, v_pinned FROM op.responder_menu_pins p
     WHERE p.session_key = p_session AND p.responder_id = p_responder;
    IF NOT coalesce(v_pinned, false) THEN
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
        INSERT INTO op.responder_menu_pins (session_key, responder_id, alert_id) VALUES (p_session, p_responder, v_alert)
        ON CONFLICT (session_key, responder_id) DO NOTHING;
        -- A concurrent first callback may have pinned first: its pin stands.
        v_alert := NULL;
        SELECT p.alert_id INTO v_alert FROM op.responder_menu_pins p
         WHERE p.session_key = p_session AND p.responder_id = p_responder;
    END IF;
    RETURN QUERY
    SELECT a.id, a.incident_id, a.role, a.outcome, i.reference, i.severity, i.category, i.ward, i.landmark, i.language,
           (i.state NOT IN ('closed', 'merged') AND EXISTS (
                SELECT 1 FROM op.assignments s
                 WHERE s.alert_id = a.id
                   AND (s.released_at IS NULL
                        OR EXISTS (SELECT 1 FROM op.event_keys k
                                    WHERE k.incident_id = a.incident_id
                                      AND k.idem_key = 'ussd:' || encode(p_session, 'hex') || ':status')))),
           (a.outcome = 'no_response' AND i.state IN ('dispatching', 'assigned', 'on_scene')
            AND NOT EXISTS (SELECT 1 FROM op.assignments s
                             WHERE s.incident_id = a.incident_id AND s.role = a.role AND s.released_at IS NULL)),
           EXISTS (SELECT 1 FROM op.assignments s
                     JOIN op.responder_menu_pins p ON p.session_key = p_session AND p.responder_id = p_responder
                    WHERE s.alert_id = a.id AND s.released_at IS NULL AND s.accepted_at > p.pinned_at)
      FROM op.alerts a JOIN op.incidents i ON i.id = a.incident_id
     WHERE a.id = v_alert AND a.responder_id = p_responder;
END
$$;

REVOKE ALL ON FUNCTION op.responder_menu_alert(bytea, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.responder_menu_alert(bytea, uuid) TO op_intake;
