-- No record goes missing unseen (ADR-0071; UX audit F-47).

-- 1. The event log and the outbox take no change back (F-47), whoever asks: no
--    runtime role owns a table, so none can disable a trigger. The owner still
--    can, and op.audit_gaps finds what they then did.
CREATE FUNCTION op.append_only() RETURNS trigger
LANGUAGE plpgsql
SET search_path = op, pg_temp
AS $$
BEGIN
    RAISE EXCEPTION 'op.% is append-only', TG_TABLE_NAME USING ERRCODE = 'SA403';
END
$$;
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON op.incident_events
    FOR EACH ROW EXECUTE FUNCTION op.append_only();

--    The relay marks a row as delivered, once. Nothing else changes one. The
--    retention of a later milestone must allow for delivered rows.
CREATE TRIGGER append_only BEFORE UPDATE ON op.outbox
    FOR EACH ROW WHEN (OLD.delivered_at IS NOT NULL OR NEW.delivered_at IS NULL
                       OR (OLD.id, OLD.topic, OLD.created_at, OLD.payload) IS DISTINCT FROM (NEW.id, NEW.topic, NEW.created_at, NEW.payload))
    EXECUTE FUNCTION op.append_only();
CREATE TRIGGER no_delete BEFORE DELETE ON op.outbox
    FOR EACH ROW EXECUTE FUNCTION op.append_only();
CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.outbox
    FOR EACH STATEMENT EXECUTE FUNCTION op.append_only();

--    A partition gets the row trigger from its parent, but not the one against
--    TRUNCATE. The relay's leader runs this function, so a partition that
--    somebody made by hand gets it too. It gives way after half a second if the
--    log is being read (verify-coverage takes minutes): every report waits behind
--    a request for the lock. As in 0001 in all else.
CREATE OR REPLACE FUNCTION op.ensure_event_partitions(p_months_ahead int) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
SET lock_timeout = '500ms'
AS $$
DECLARE
    v_month   date := date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC')::date;
    v_lo      timestamptz;
    v_hi      timestamptz;
    v_name    text;
    v_created int := 0;
BEGIN
    FOR i IN 0 .. p_months_ahead LOOP
        v_lo := (v_month + make_interval(months => i))::timestamp AT TIME ZONE 'UTC';
        v_hi := (v_month + make_interval(months => i + 1))::timestamp AT TIME ZONE 'UTC';
        v_name := 'incident_events_y' || to_char(v_lo AT TIME ZONE 'UTC', 'YYYY')
                  || 'm' || to_char(v_lo AT TIME ZONE 'UTC', 'MM');
        IF to_regclass('op.' || v_name) IS NULL THEN
            EXECUTE format('CREATE TABLE op.%I PARTITION OF op.incident_events FOR VALUES FROM (%L) TO (%L)',
                           v_name, v_lo, v_hi);
            v_created := v_created + 1;
        END IF;
    END LOOP;
    FOR v_name IN
        SELECT c.relname FROM pg_inherits h JOIN pg_class c ON c.oid = h.inhrelid
         WHERE h.inhparent = 'op.incident_events'::regclass
           AND NOT EXISTS (SELECT 1 FROM pg_trigger t WHERE t.tgrelid = c.oid AND t.tgname = 'no_truncate')
    LOOP
        EXECUTE format('CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.%I FOR EACH STATEMENT EXECUTE FUNCTION op.append_only()', v_name);
    END LOOP;
    RETURN v_created;
END
$$;
CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.incident_events
    FOR EACH STATEMENT EXECUTE FUNCTION op.append_only();
--    Only the triggers. The relay makes the partitions: an event in the DEFAULT
--    partition stops that, and must not stop this migration.
SELECT op.ensure_event_partitions(-1);

-- 2. What the check reads. The records of all four logs, in one form.
CREATE VIEW op.audit_records AS
    SELECT id, recorded_at AS at, type, incident_id AS inc, staff_id AS staff, logic_version AS logic, payload_salt AS salt, payload
      FROM op.incident_events
    UNION ALL
    SELECT event_id, occurred_at, event_type, incident_id, staff_id, NULL, payload_salt, payload FROM op.console_audit_events
    UNION ALL
    SELECT id, revealed_at, 'privacy.phone_revealed', incident_id, staff_id, NULL, payload_salt, jsonb_build_object('reason', reason)
      FROM op.reveal_log
    UNION ALL
    SELECT id, recorded_at, 'dispatch.' || action, NULL, staff_id, NULL, payload_salt,
           jsonb_strip_nulls(jsonb_build_object('reason', reason, 'failures', failures, 'window', window_size))
      FROM op.dispatch_control_log;

--    The number of the transaction that wrote an outbox row, and its records, for the
--    correction of a row that cannot be read (runbook outbox-poison-row).
CREATE FUNCTION op.written_with(p_row uuid) RETURNS TABLE (tx xid, id uuid, at timestamptz, type text, inc uuid)
LANGUAGE sql STABLE
SET search_path = op, pg_temp
AS $$
    SELECT o.xmin, r.id, r.at, r.type, r.inc FROM op.outbox o CROSS JOIN LATERAL (
        SELECT id FROM op.incident_events WHERE xmin = o.xmin
        UNION ALL SELECT event_id FROM op.console_audit_events WHERE xmin = o.xmin
        UNION ALL SELECT id FROM op.reveal_log WHERE xmin = o.xmin
        UNION ALL SELECT id FROM op.dispatch_control_log WHERE xmin = o.xmin) w JOIN op.audit_records r ON r.id = w.id
     WHERE o.id = p_row
$$;

--    Sauti has no record from before this day. One that says so was changed.
CREATE FUNCTION op.audit_start() RETURNS timestamptz
LANGUAGE sql IMMUTABLE
AS $$ SELECT '2026-01-01 00:00:00+00'::timestamptz $$;

--    The smallest UUID of a moment, whatever its version: it ends a span and begins
--    the next one, and no ID is between them.
CREATE FUNCTION op.id_from(p_at timestamptz) RETURNS uuid
LANGUAGE sql IMMUTABLE
SET search_path = op, pg_temp
AS $$ SELECT (lpad(to_hex(greatest(floor(extract(epoch FROM p_at) * 1000), 0)::bigint), 12, '0') || repeat('0', 20))::uuid $$;

CREATE FUNCTION op.payload_sum(p_salt bytea, p_payload jsonb) RETURNS text
LANGUAGE sql STABLE
SET search_path = op, pg_temp
AS $$ SELECT encode(sha256(p_salt || convert_to(p_payload::text, 'UTF8')), 'hex') $$;

--    What does not agree between the records and the outbox (sautictl
--    verify-coverage), for the records of one span of time. A record without its
--    entry is "missing", an entry without its record is "gone", and "changed" is
--    both: the record is not what was entered. The hash is worked out again from
--    the record, so a rewritten payload shows. It returns no payload.
CREATE FUNCTION op.audit_gaps(p_from timestamptz, p_to timestamptz)
RETURNS TABLE (problem text, event_id uuid, event_type text, incident_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
    WITH record AS (
        SELECT r.id, true AS named, r.at, r.type, r.inc, r.staff, r.logic, op.payload_sum(r.salt, r.payload) AS sum
          FROM op.audit_records r WHERE r.at >= p_from AND r.at < p_to
    ), entry AS (
        -- An ID begins with the time at which it was made: within a moment of the
        -- record's. sautictl reports an entry whose two times disagree, and one
        -- that it cannot read. A cast that fails would quote the value in its error.
        -- An entry that names no record fits none, also if its own ID is a record's.
        SELECT coalesce(p.id, o.id) AS id, p.id IS NOT NULL AS named, p.at, o.payload ->> 'event_type' AS type, p.inc, p.staff, o.payload ->> 'logic_version' AS logic,
               o.payload ->> 'payload_sha256' AS sum
          FROM op.outbox o CROSS JOIN LATERAL (
              SELECT CASE WHEN pg_input_is_valid(o.payload ->> 'event_id', 'uuid') THEN (o.payload ->> 'event_id')::uuid END AS id,
                     CASE WHEN pg_input_is_valid(o.payload ->> 'occurred_at', 'timestamptz') THEN (o.payload ->> 'occurred_at')::timestamptz END AS at,
                     CASE WHEN pg_input_is_valid(o.payload ->> 'incident_id', 'uuid') THEN (o.payload ->> 'incident_id')::uuid END AS inc,
                     CASE WHEN pg_input_is_valid(o.payload ->> 'staff_id', 'uuid') THEN (o.payload ->> 'staff_id')::uuid END AS staff) p
         WHERE o.topic = 'audit'
           AND o.id >= op.id_from(p_from - interval '1 hour') AND o.id < op.id_from(p_to + interval '1 hour 1 millisecond') -- id_from rounds down
           AND p.at >= p_from AND p.at < p_to
    ), odd AS (
        SELECT 'missing' AS side, x.* FROM (SELECT * FROM record EXCEPT ALL SELECT * FROM entry) x
        UNION ALL
        SELECT 'gone', x.* FROM (SELECT * FROM entry EXCEPT ALL SELECT * FROM record) x
    )
    SELECT CASE WHEN count(DISTINCT odd.side) = 2 THEN 'changed' ELSE min(odd.side) END, odd.id, coalesce(min(odd.type), ''), (array_agg(odd.inc))[1]
      FROM odd GROUP BY odd.id ORDER BY min(odd.at), odd.id
$$;

--    When the first record was made, and the store's clock. The first record may
--    be gone. Its entry was then made within the hour after it, or sautictl
--    reports that entry's times. An entry's ID tells when, and is in the ledger;
--    op.outbox.created_at is not, so nothing here relies on it. The time is read
--    from the bits: uuid_extract_timestamp has no answer for another version.
CREATE FUNCTION op.audit_span() RETURNS TABLE (began timestamptz, now timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
    SELECT least((SELECT min(r.at) FROM op.audit_records r WHERE r.at >= op.audit_start() AND isfinite(r.at)),
                 (SELECT to_timestamp(('\x0000'::bytea || substring(uuid_send(o.id) FROM 1 FOR 6))::bigint / 1000.0) - interval '1 hour' FROM op.outbox o
                   WHERE o.id >= op.id_from(op.audit_start()) ORDER BY o.id LIMIT 1)),
           clock_timestamp()
$$;

--    Records of a time that no span covers, so that audit_gaps never sees them: of
--    more than a day ahead (aheadMax in internal/audit/reconcile.go), or from
--    before Sauti. The caller cannot ask for others.
CREATE FUNCTION op.audit_misdated() RETURNS TABLE (event_id uuid, event_type text, incident_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
    SELECT r.id, r.type, r.inc FROM op.audit_records r WHERE r.at < op.audit_start() OR r.at > clock_timestamp() + interval '24 hours' ORDER BY r.at, r.id
$$;

--    How many records there are, whatever the outbox says.
CREATE FUNCTION op.audit_count() RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$ SELECT count(*) FROM op.audit_records $$;

REVOKE ALL ON FUNCTION op.audit_count(), op.audit_gaps(timestamptz, timestamptz), op.audit_span(), op.audit_misdated(), op.audit_start(),
    op.id_from(timestamptz), op.payload_sum(bytea, jsonb), op.append_only(), op.written_with(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.audit_count(), op.audit_gaps(timestamptz, timestamptz), op.audit_span(), op.audit_misdated() TO op_readonly;
