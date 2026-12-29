-- Three things that the runbooks ask of a coordinator and the console could
-- not do (docs/reference/design-changes.md, "What is still open").
--
--  1. A health centre that answers by phone acknowledges the case to a person,
--     and nothing recorded it: Sauti went on calling the next centre.
--  2. The caller can give another number to be called back on (screen 8). The
--     console showed only the number that they rang from.
--  3. Search needs no change here: op.incidents has an index on the reference.

-- 1. As op.acknowledge_forward (0015), by a person, whose ID goes in the event.
--    The key is the same one, so a centre that presses 1 at the same moment is
--    recorded once.
CREATE FUNCTION op.acknowledge_forward_console(p_incident uuid, p_facility text, p_staff uuid) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
DECLARE
    v_f  op.forwards%ROWTYPE;
    v_ev record;
BEGIN
    IF p_staff IS NULL THEN
        PERFORM op.reject('acknowledging for a health centre requires staff identity');
    END IF;
    PERFORM 1 FROM op.incidents i WHERE i.id = p_incident FOR UPDATE;
    SELECT * INTO v_f FROM op.forwards f WHERE f.incident_id = p_incident AND f.facility_id = p_facility;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'no forward of % to %', p_incident, p_facility USING ERRCODE = 'SA404';
    END IF;
    IF v_f.acknowledged_at IS NOT NULL THEN
        RETURN false;
    END IF;
    SELECT * INTO v_ev FROM op.append_event_core(p_incident, NULL, 'incident.forward_acknowledged',
        jsonb_build_object('facility', p_facility), 'staff', p_staff, 'forward_ack:' || p_facility, NULL);
    UPDATE op.forwards f SET acknowledged_at = v_ev.recorded_at WHERE f.incident_id = p_incident AND f.facility_id = p_facility;
    PERFORM op.wake_dispatch(p_incident);
    RETURN true;
END
$$;

-- 2. The log says which number was shown. A row from before today showed the
--    number that the caller rang from, and its hash in the ledger stays right:
--    the view adds "number" only for the other one.
ALTER TABLE op.reveal_log ADD COLUMN number text NOT NULL DEFAULT 'rang_from' CHECK (number IN ('rang_from', 'callback'));

-- What the ledger holds of a reveal. The function and the view
-- below must agree, so there is one.
CREATE FUNCTION op.reveal_payload(p_reason text, p_number text) RETURNS jsonb
LANGUAGE sql IMMUTABLE
SET search_path = op, pg_temp
AS $$ SELECT jsonb_strip_nulls(jsonb_build_object('reason', p_reason, 'number', nullif(p_number, 'rang_from'))) $$;

DROP FUNCTION op.reveal_caller_phone(uuid, text, uuid);

CREATE FUNCTION op.reveal_caller_phone(p_incident uuid, p_number text, p_reason text, p_staff uuid)
RETURNS TABLE (source text, row_id uuid, phone_ct bytea, phone_key_id text, revealed_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
DECLARE
    v_c      record;
    v_rev_id uuid := uuidv7();
    v_at     timestamptz := clock_timestamp();
    v_salt   bytea;
BEGIN
    IF p_staff IS NULL THEN
        PERFORM op.reject('phone reveal requires staff identity');
    END IF;
    IF p_reason IS NULL OR p_reason NOT IN ('callback', 'safety_escalation', 'dsr_verification', 'legal_order') THEN
        PERFORM op.reject('invalid phone reveal reason');
    END IF;
    IF p_number IS NULL OR p_number NOT IN ('rang_from', 'callback') THEN
        PERFORM op.reject('invalid phone reveal number');
    END IF;
    PERFORM 1 FROM op.incidents i WHERE i.id = p_incident;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'unknown incident %', p_incident USING ERRCODE = 'SA404';
    END IF;
    IF p_number = 'callback' THEN
        SELECT c.source, c.row_id, c.ct, c.key_id INTO v_c
          FROM op.caller_contact(p_incident) c WHERE c.source = 'incident_identifiers';
    ELSE
        SELECT 'sessions'::text AS source, s.id AS row_id, s.phone_ct AS ct, s.phone_key_id AS key_id INTO v_c
          FROM op.sessions s
         WHERE s.incident_id = p_incident AND s.phone_ct IS NOT NULL AND s.phone_key_id IS NOT NULL
         ORDER BY s.started_at DESC, s.id DESC
         LIMIT 1;
    END IF;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'no sealed phone for incident %', p_incident USING ERRCODE = 'SA404';
    END IF;
    INSERT INTO op.reveal_log (id, incident_id, staff_id, reason, number, revealed_at)
    VALUES (v_rev_id, p_incident, p_staff, p_reason, p_number, v_at)
    RETURNING payload_salt INTO v_salt;
    INSERT INTO op.outbox (id, topic, payload)
    VALUES (v_rev_id, 'audit', jsonb_build_object(
        'entry_id',       v_rev_id,
        'event_id',       v_rev_id,
        'occurred_at',    v_at,
        'event_type',     'privacy.phone_revealed',
        'incident_id',    p_incident,
        'staff_id',       p_staff,
        'logic_version',  NULL,
        'payload_sha256', op.payload_sum(v_salt, op.reveal_payload(p_reason, p_number))));
    RETURN QUERY SELECT v_c.source, v_c.row_id, v_c.ct, v_c.key_id, v_at;
END
$$;

-- As in 0055 in all else.
CREATE OR REPLACE VIEW op.audit_records AS
    SELECT id, recorded_at AS at, type, incident_id AS inc, staff_id AS staff, logic_version AS logic, payload_salt AS salt, payload
      FROM op.incident_events
    UNION ALL
    SELECT id, recorded_at, type, incident_id, NULL, NULL, payload_salt, payload FROM op.control_changes
    UNION ALL
    SELECT event_id, occurred_at, event_type, incident_id, staff_id, NULL, payload_salt, payload FROM op.console_audit_events
    UNION ALL
    SELECT id, revealed_at, 'privacy.phone_revealed', incident_id, staff_id, NULL, payload_salt, op.reveal_payload(reason, number)
      FROM op.reveal_log
    UNION ALL
    SELECT id, recorded_at, 'dispatch.' || action, NULL, staff_id, NULL, payload_salt,
           jsonb_strip_nulls(jsonb_build_object('reason', reason, 'failures', failures, 'window', window_size))
      FROM op.dispatch_control_log;

REVOKE ALL ON FUNCTION op.acknowledge_forward_console(uuid, text, uuid), op.reveal_caller_phone(uuid, text, text, uuid),
    op.reveal_payload(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.acknowledge_forward_console(uuid, text, uuid), op.reveal_caller_phone(uuid, text, text, uuid) TO op_console;
