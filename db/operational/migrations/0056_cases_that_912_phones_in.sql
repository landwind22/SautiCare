-- A coordinator enters a case that 912 phones in (ADR-0073). Used only with the
-- gated flag ems_phoned_cases on, which waits for the DPO. No table and no
-- column: a new value of channel, and a flag on the incident. The last statement
-- is for the coordinator line.

-- 1. Both lists only grow, so every stored row still satisfies them. A report
--    entered on the console is never resumed: op.check_session_resumed is as it was.
ALTER TABLE op.incidents DROP CONSTRAINT incidents_channel_check,
    ADD CONSTRAINT incidents_channel_check CHECK (channel IN ('ussd_at', 'ussd_ucc', 'ivr', 'console'));
ALTER TABLE op.sessions DROP CONSTRAINT sessions_channel_check,
    ADD CONSTRAINT sessions_channel_check CHECK (channel IN ('ussd_at', 'ussd_ucc', 'ivr', 'console'));

-- 2. Who entered it. The answers are the caller's, and intake records them; that
--    a coordinator took them down from 912 is a staff event, which only the
--    console may write. Recorded before the first answer, once.
CREATE FUNCTION op.record_phoned_in(p_incident uuid, p_staff uuid) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
BEGIN
    IF p_staff IS NULL THEN
        PERFORM op.reject('entering a case requires staff identity');
    END IF;
    PERFORM 1 FROM op.incidents i WHERE i.id = p_incident AND i.channel = 'console';
    IF NOT FOUND THEN
        RAISE EXCEPTION 'incident % was not entered on the console', p_incident USING ERRCODE = 'SA404';
    END IF;
    PERFORM op.append_incident_event(p_incident, NULL, 'incident.flagged', jsonb_build_object('flag', 'ems_phoned_in'),
                                     'staff', p_staff, 'console:phoned_in', NULL);
END
$$;
REVOKE ALL ON FUNCTION op.record_phoned_in(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.record_phoned_in(uuid, uuid) TO op_console;

--    Intake and the voice line may open a case on any channel. One from the console
--    takes no answer before that event, so without a member of staff it never has a
--    severity or a place, and is never dispatched. It holds with the flag off too.
CREATE FUNCTION op.phoned_in_before_answers() RETURNS trigger
LANGUAGE plpgsql
SET search_path = op, pg_temp
AS $$
BEGIN
    PERFORM 1 FROM op.incidents i
      WHERE i.id = NEW.incident_id AND i.channel = 'console' AND NOT 'ems_phoned_in' = ANY (i.flags);
    IF FOUND THEN
        PERFORM op.reject('a case from the console takes no answer before it is recorded who entered it');
    END IF;
    RETURN NEW;
END
$$;
REVOKE ALL ON FUNCTION op.phoned_in_before_answers() FROM PUBLIC;
CREATE TRIGGER incident_events_phoned_in_first BEFORE INSERT ON op.incident_events
    FOR EACH ROW WHEN (NEW.type = 'screen.answered') EXECUTE FUNCTION op.phoned_in_before_answers();

-- 3. ivr-controller reads when it last rang about an incident, so that callers
--    who are put through keep the line for a limited time only.
GRANT SELECT (last_call_at) ON op.coordinator_calls TO op_ivr;
