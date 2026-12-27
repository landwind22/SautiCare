-- The responder menu says whether alerts reach a responder who is on duty
-- (F-31, F-43; ADR-0070): not once their certificate, insurance or kit check
-- has lapsed.
GRANT EXECUTE ON FUNCTION op.responder_eligible_now(uuid) TO op_intake;

-- A coordinator decides on the state that they were shown (F-48, F-50). While
-- they type the confirmation, a colleague may resume dispatch and the stopping
-- rule may suspend it again: the first approval must not clear the second
-- suspension. So it is refused (false) once another decision stands.
CREATE FUNCTION op.decide_dispatch(p_suspend boolean, p_reason text, p_staff uuid, p_seen timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
BEGIN
    PERFORM 1 FROM op.dispatch_control c WHERE c.changed_at = p_seen FOR UPDATE;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    IF p_suspend THEN
        RETURN op.suspend_dispatch(p_reason, p_staff);
    END IF;
    RETURN op.resume_dispatch(p_reason, p_staff);
END
$$;
GRANT EXECUTE ON FUNCTION op.decide_dispatch(boolean, text, uuid, timestamptz) TO op_console;
