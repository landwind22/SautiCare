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
--    has no substance before that event, and only a member of staff can write it. So
--    without one it never has an answer, a severity or a place, and is never
--    dispatched. It can be rung about, flagged and closed, as the sweeper does with
--    any report that stops. All of it holds with the flag off too. The write path
--    keeps staff events to the console's login (op.append_event_core), which has only
--    the function above for this one. So no caller's report can have the flag, which
--    keeps Sauti from ringing 912.
CREATE FUNCTION op.phoned_in_by_staff_first() RETURNS trigger
LANGUAGE plpgsql
SET search_path = op, pg_temp
AS $$
BEGIN
    IF NEW.type = 'incident.flagged' THEN
        IF NEW.payload ->> 'flag' = 'ems_phoned_in' AND (NEW.actor_kind <> 'staff' OR NEW.staff_id IS NULL) THEN
            PERFORM op.reject('only a member of staff says that 912 phoned a case in');
        END IF;
        RETURN NEW;
    END IF;
    PERFORM 1 FROM op.incidents i
      WHERE i.id = NEW.incident_id AND i.channel = 'console' AND NOT 'ems_phoned_in' = ANY (i.flags);
    IF FOUND THEN
        PERFORM op.reject(NEW.type || ': a case from the console waits for the member of staff who entered it');
    END IF;
    RETURN NEW;
END
$$;
REVOKE ALL ON FUNCTION op.phoned_in_by_staff_first() FROM PUBLIC;
CREATE TRIGGER incident_events_phoned_in_first BEFORE INSERT ON op.incident_events
    FOR EACH ROW WHEN (NEW.type NOT IN ('session.started', 'incident.escalated', 'incident.closed'))
    EXECUTE FUNCTION op.phoned_in_by_staff_first();

-- 3. The masked bridge: the number that 912 gave reaches the responders of its own
--    case, because the responder rings that number and whoever missed the call
--    rings back. Once the case has joined another, the responder rings the caller
--    of that one, and the number reaches nobody. All else is as in 0053.
CREATE OR REPLACE FUNCTION op.bridge_targets_for_caller(p_macs bytea[])
RETURNS TABLE (incident_id uuid, reference text, role text, responder_id uuid, language text)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
    SELECT s.incident_id, i.reference, s.role, s.responder_id, coalesce(own.language, i.language)
      FROM op.assignments s JOIN op.incidents i ON i.id = s.incident_id
      CROSS JOIN LATERAL (
            SELECT m.language FROM op.sessions x JOIN op.incidents m ON m.id = x.incident_id
             WHERE x.phone_mac = ANY (p_macs) AND (m.id = i.id OR m.merged_into = i.id AND x.channel <> 'console')
             ORDER BY x.started_at DESC
             LIMIT 1) own
     WHERE s.released_at IS NULL AND i.state NOT IN ('closed', 'merged')
     ORDER BY s.accepted_at DESC
$$;

-- 4. ivr-controller reads when it last rang about an incident, so that callers
--    who are put through keep the line for a limited time only.
GRANT SELECT (last_call_at) ON op.coordinator_calls TO op_ivr;
