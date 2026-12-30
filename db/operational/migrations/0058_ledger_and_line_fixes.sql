-- Gaps that an audit of the ledger, the line and the registry found.

-- 1. An acknowledgement on the console ends the rings that it answers, and no
--    others, as one by telephone does since 0053. It set the count of rings to 0
--    also when a newer escalation had begun to ring: that one then rang again at
--    once, and the backup line later than it should. As in 0045 in all else.
CREATE OR REPLACE FUNCTION op.acknowledge_escalation_console(p_incident uuid, p_seq bigint, p_staff uuid) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
DECLARE
    v_at      timestamptz := clock_timestamp();
    v_changed int := 0;
BEGIN
    IF p_staff IS NULL THEN
        PERFORM op.reject('acknowledging an escalation requires staff identity');
    END IF;
    IF p_seq IS NULL OR p_seq <= 0 THEN
        PERFORM op.reject('acknowledgement sequence must be positive');
    END IF;
    PERFORM 1 FROM op.incidents i WHERE i.id = p_incident;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'unknown incident %', p_incident USING ERRCODE = 'SA404';
    END IF;
    PERFORM 1 FROM op.incident_events e
     WHERE e.incident_id = p_incident AND e.seq = p_seq AND e.type = 'incident.escalated';
    IF NOT FOUND THEN
        PERFORM op.reject('sequence does not match an escalation on this incident');
    END IF;
    INSERT INTO op.coordinator_calls AS c (incident_id, acked_seq, calls, last_call_at, acknowledged_at)
    VALUES (p_incident, p_seq, 0, NULL, v_at)
    ON CONFLICT (incident_id) DO UPDATE
        SET acked_seq       = EXCLUDED.acked_seq,
            calls           = CASE WHEN c.rung_seq > p_seq THEN c.calls ELSE 0 END,
            last_call_at    = CASE WHEN c.rung_seq > p_seq THEN c.last_call_at END,
            acknowledged_at = v_at
        WHERE EXCLUDED.acked_seq > c.acked_seq;
    GET DIAGNOSTICS v_changed = ROW_COUNT;
    IF v_changed > 0 THEN
        PERFORM op.enqueue_console_audit(uuidv7(), v_at, 'escalation.acknowledged', p_incident, p_staff,
                                         jsonb_build_object('seq', p_seq));
    END IF;
END
$$;

-- 2. Only a staff event names a member of staff. op.append_event_core let any
--    login write an event of the system or of a caller with the name of one, and
--    the ledger copies that name. The rule is the table's, as in 0027: it holds
--    whatever version of the write path runs, and on every partition. NOT VALID:
--    new events are checked, and the stored ones are not read here. To validate
--    them, see the runbook database-migrations.
ALTER TABLE op.incident_events
    ADD CONSTRAINT incident_events_staff_only
    CHECK (staff_id IS NULL OR actor_kind = 'staff') NOT VALID;

-- 3. One month that cannot have its partition does not keep the later months from
--    theirs. An event of that month in the DEFAULT partition is the usual cause.
--    The function names each such month with the reason, and the relay reports it.
--    A lock that it does not get still ends the run: every report waits behind it,
--    and the next month would need the same lock. The return type changes, so the
--    function is dropped and created. As in 0054 in all else.
DROP FUNCTION op.ensure_event_partitions(int);
CREATE FUNCTION op.ensure_event_partitions(p_months_ahead int) RETURNS TABLE (created int, failed text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
SET lock_timeout = '500ms'
AS $$
DECLARE
    v_month date := date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC')::date;
    v_lo    timestamptz;
    v_hi    timestamptz;
    v_name  text;
BEGIN
    created := 0;
    failed := '{}';
    FOR i IN 0 .. p_months_ahead LOOP
        v_lo := (v_month + make_interval(months => i))::timestamp AT TIME ZONE 'UTC';
        v_hi := (v_month + make_interval(months => i + 1))::timestamp AT TIME ZONE 'UTC';
        v_name := 'incident_events_y' || to_char(v_lo AT TIME ZONE 'UTC', 'YYYY')
                  || 'm' || to_char(v_lo AT TIME ZONE 'UTC', 'MM');
        IF to_regclass('op.' || v_name) IS NULL THEN
            BEGIN
                EXECUTE format('CREATE TABLE op.%I PARTITION OF op.incident_events FOR VALUES FROM (%L) TO (%L)',
                               v_name, v_lo, v_hi);
                created := created + 1;
            EXCEPTION
                WHEN lock_not_available THEN RAISE;
                WHEN OTHERS THEN failed := failed || (v_name || ': ' || SQLERRM);
            END;
        END IF;
    END LOOP;
    FOR v_name IN
        SELECT c.relname FROM pg_inherits h JOIN pg_class c ON c.oid = h.inhrelid
         WHERE h.inhparent = 'op.incident_events'::regclass
           AND NOT EXISTS (SELECT 1 FROM pg_trigger t WHERE t.tgrelid = c.oid AND t.tgname = 'no_truncate')
    LOOP
        EXECUTE format('CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.%I FOR EACH STATEMENT EXECUTE FUNCTION op.append_only()', v_name);
    END LOOP;
    RETURN NEXT;
END
$$;
REVOKE ALL ON FUNCTION op.ensure_event_partitions(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.ensure_event_partitions(int) TO op_relay;

--    How many of the coming months have their partition, up to the first that has
--    none. The relay exports it beside op.default_partition_rows().
CREATE FUNCTION op.event_partitions_ahead() RETURNS int
LANGUAGE sql STABLE
SET search_path = op, pg_temp
AS $$
    SELECT min(i) - 1 FROM generate_series(1, 122) i
     WHERE NOT EXISTS (
        SELECT 1 FROM pg_inherits h JOIN pg_class c ON c.oid = h.inhrelid
         WHERE h.inhparent = 'op.incident_events'::regclass
           AND c.relname = 'incident_events_y' || to_char(date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC')
                                                          + make_interval(months => i), 'YYYY"m"MM'))
$$;
REVOKE ALL ON FUNCTION op.event_partitions_ahead() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.event_partitions_ahead() TO op_relay, op_readonly;

-- 4. A reference to a person who makes a data-subject request is not their
--    telephone number. A Ugandan number has 9 digits after its 0 or 256, so 9 in
--    a row are refused, however they are written. A UUID and a hash are taken:
--    many have 9 decimal digits in a row by chance, and no telephone number has
--    either shape. The Go rule is the same (internal/dsr). What a reference looks
--    like is the DPO's decision (D-8). As in 0047 in all else.
CREATE OR REPLACE FUNCTION op.create_dsr_request(
    p_request_type text, p_incident uuid, p_subject_ref text, p_staff uuid
) RETURNS op.dsr_requests
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
DECLARE
    v_row op.dsr_requests%ROWTYPE;
    v_at  timestamptz := clock_timestamp();
BEGIN
    IF p_staff IS NULL THEN
        PERFORM op.reject('DSR creation requires staff identity');
    END IF;
    IF p_request_type IS NULL OR p_request_type NOT IN (
        'access', 'rectification', 'erasure', 'withdrawal', 'objection', 'reconsideration'
    ) THEN
        PERFORM op.reject('invalid DSR request type');
    END IF;
    IF regexp_replace(p_subject_ref, '[^0-9a-zA-Z]', '', 'g') ~ '[0-9]{9}'
       AND p_subject_ref !~ '^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$'
       AND p_subject_ref !~ '^[0-9a-fA-F]{32,64}$' THEN
        PERFORM op.reject('subject_ref holds 9 or more digits in a row, like a telephone number');
    END IF;
    IF p_subject_ref IS NULL OR p_subject_ref !~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$' THEN
        PERFORM op.reject('invalid opaque subject_ref');
    END IF;
    IF p_incident IS NOT NULL THEN
        PERFORM 1 FROM op.incidents i WHERE i.id = p_incident;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'unknown incident %', p_incident USING ERRCODE = 'SA404';
        END IF;
    END IF;
    INSERT INTO op.dsr_requests (request_type, status, incident_id, subject_ref, received_at, due_at, staff_id, updated_at)
    VALUES (p_request_type, 'received', p_incident, p_subject_ref, v_at, v_at + interval '14 days', p_staff, v_at)
    RETURNING * INTO v_row;
    PERFORM op.enqueue_console_audit(v_row.id, v_at, 'dsr.created', p_incident, p_staff,
                                     jsonb_build_object('request_type', p_request_type));
    RETURN v_row;
END
$$;

-- 5. A retired entry comes back only if no other entry that is not retired has its
--    number: the menu knows neither of two. The lock is the one of
--    op.register_responder_once (0049), so nobody registers the number meanwhile.
--    The check is here, and op.set_responder_gates_console calls it, so it holds
--    for every caller. It compares the keyed hash of the number that each entry
--    has: two entries whose hashes were made under different keys are not seen as
--    one number. As in 0044 in all else.
CREATE OR REPLACE FUNCTION op.set_responder_gates(
    p_id uuid, p_certified_at timestamptz, p_insured_until timestamptz, p_kit_ok boolean, p_status text
) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
BEGIN
    IF p_status <> 'retired' THEN
        LOCK TABLE op.responders IN SHARE ROW EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM op.responders r JOIN op.responders o ON o.phone_mac = r.phone_mac AND o.id <> r.id
                    WHERE r.id = p_id AND r.status = 'retired' AND o.status <> 'retired') THEN
            PERFORM op.reject('another entry that is not retired has the number of this retired entry');
        END IF;
    END IF;
    UPDATE op.responders
       SET certified_at = p_certified_at,
           certified_until = CASE
               WHEN certified_until IS NOT NULL AND p_certified_at IS NOT NULL AND certified_until <= p_certified_at THEN NULL
               ELSE certified_until
           END,
           insured_until = p_insured_until,
           kit_ok = p_kit_ok,
           status = p_status,
           updated_at = clock_timestamp()
     WHERE id = p_id;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'unknown responder %', p_id USING ERRCODE = 'SA404';
    END IF;
END
$$;
