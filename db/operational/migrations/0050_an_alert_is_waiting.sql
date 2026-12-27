-- One toll-free number (ADR-0067): a responder who missed Sauti's call and
-- rings back reaches ivr-controller, which tells them that an alert waits on
-- the USSD code. That is one yes or no, so the voice role gets only that: no
-- reference, place or severity, and nothing to write. The conditions are
-- those of op.responder_menu_alert (0041), so the voice line names an alert
-- exactly when the menu can still answer it.
CREATE FUNCTION op.responder_alert_waits(p_responder uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
    SELECT EXISTS (
        SELECT 1 FROM op.alerts a JOIN op.incidents i ON i.id = a.incident_id
         WHERE a.responder_id = p_responder AND a.sent_at > clock_timestamp() - interval '1 hour'
           AND (a.outcome = 'pending'
                OR (a.outcome = 'no_response' AND i.state IN ('dispatching', 'assigned', 'on_scene')
                    AND NOT EXISTS (SELECT 1 FROM op.assignments s
                                     WHERE s.incident_id = a.incident_id AND s.role = a.role AND s.released_at IS NULL))))
$$;

REVOKE ALL ON FUNCTION op.responder_alert_waits(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.responder_alert_waits(uuid) TO op_ivr;
