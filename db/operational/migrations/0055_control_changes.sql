-- Who changed what outside an incident (ADR-0072; UX audit F-44, F-45).

-- 1. op.control_changes holds the changes that are no incident event, and that
--    no signed-in person made through the console: that person's name goes to
--    op.console_audit_events (0046). Each row has one entry in the ledger. Its
--    payload holds IDs, codes and times only, and as "by" the database role: a
--    key press and a command say no more than that of who it was (F-46).
--    The table is kept for 5 years after the study, as the ledger is, and the
--    incidents only for 12 months. So it does not refer to them with a foreign key,
--    which would refuse to let them go.
CREATE TABLE op.control_changes (
    id           uuid        PRIMARY KEY DEFAULT uuidv7(),
    recorded_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    type         text        NOT NULL CHECK (type ~ '^[a-z]+\.[a-z_]+$'),
    incident_id  uuid,
    payload      jsonb       NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    payload_salt bytea       NOT NULL DEFAULT uuid_send(gen_random_uuid()) CHECK (octet_length(payload_salt) = 16)
);
CREATE INDEX control_changes_incident ON op.control_changes (incident_id, recorded_at) WHERE incident_id IS NOT NULL;
CREATE INDEX control_changes_recorded ON op.control_changes (recorded_at);
--    No role that a program uses may read it: it has the history of each responder.

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON op.control_changes
    FOR EACH ROW EXECUTE FUNCTION op.append_only();
CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.control_changes
    FOR EACH STATEMENT EXECUTE FUNCTION op.append_only();

CREATE FUNCTION op.log_change(p_type text, p_incident uuid, p_payload jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE
SET search_path = op, pg_temp
AS $$
DECLARE
    v_entry uuid := uuidv7();
    v_row   op.control_changes;
BEGIN
    INSERT INTO op.control_changes (type, incident_id, payload)
    VALUES (p_type, p_incident, p_payload || jsonb_build_object('by', session_user::text))
    RETURNING * INTO v_row;
    INSERT INTO op.outbox (id, topic, payload)
    VALUES (v_entry, 'audit', jsonb_build_object(
        'entry_id',       v_entry,
        'event_id',       v_row.id,
        'occurred_at',    v_row.recorded_at,
        'event_type',     v_row.type,
        'incident_id',    v_row.incident_id,
        'staff_id',       NULL,
        'logic_version',  NULL,
        'payload_sha256', op.payload_sum(v_row.payload_salt, v_row.payload)));
END
$$;

-- 2. The changes are logged by the tables, not by the functions that write
--    them: a new function, or an owner at a terminal, cannot leave one out.

--    The register of responders. It shows the columns that the Data Protection
--    Officer approved. Any other, such as the name, the number, the skills or one
--    that is added later, is named when it changes, and never shown. A ward is shown
--    if a gazetteer has it: a table's owner could write a name there.
CREATE FUNCTION op.log_responder() RETURNS trigger
LANGUAGE plpgsql
SET search_path = op, pg_temp
SET timezone = 'UTC'
AS $$
DECLARE
    v_old     jsonb := CASE WHEN TG_OP = 'INSERT' THEN '{}'::jsonb ELSE to_jsonb(OLD) END;
    v_new     jsonb := CASE WHEN TG_OP = 'DELETE' THEN '{}'::jsonb ELSE to_jsonb(NEW) END;
    v_changed jsonb;
    v_now     jsonb;
BEGIN
    SELECT jsonb_agg(k ORDER BY k),
           jsonb_object_agg(k, v_new -> k) FILTER (WHERE k IN ('role', 'ward', 'status', 'certified_at', 'certified_until',
               'insured_until', 'kit_ok', 'research_consent')
               AND (k <> 'ward' OR EXISTS (SELECT 1 FROM op.wards w WHERE w.id = v_new ->> k)))
      INTO v_changed, v_now
      FROM jsonb_object_keys(v_old || v_new) k
     WHERE k NOT IN ('id', 'created_at', 'updated_at') AND v_old -> k IS DISTINCT FROM v_new -> k;
    IF v_changed IS NOT NULL THEN
        PERFORM op.log_change(CASE TG_OP WHEN 'INSERT' THEN 'responder.registered' WHEN 'UPDATE' THEN 'responder.changed' ELSE 'responder.removed' END,
            NULL, jsonb_build_object('responder', (v_old || v_new) ->> 'id', 'changed', v_changed, 'now', coalesce(v_now, '{}')));
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER log_change AFTER INSERT OR UPDATE OR DELETE ON op.responders
    FOR EACH ROW EXECUTE FUNCTION op.log_responder();

--    The list of gazetteers that were loaded, not which one a program uses. The kind
--    and the version can be any text, also a name. So only the checksum is shown.
CREATE FUNCTION op.log_config_fingerprint(p text) RETURNS jsonb
LANGUAGE sql IMMUTABLE
AS $$ SELECT jsonb_build_object('fingerprint', CASE WHEN p ~ '^sha256:[0-9a-f]{64}$' THEN p ELSE '(no sha256)' END) $$;
CREATE FUNCTION op.log_config() RETURNS trigger
LANGUAGE plpgsql
SET search_path = op, pg_temp
AS $$
BEGIN
    IF TG_OP <> 'INSERT' THEN
        PERFORM op.log_change('config.withdrawn', NULL, op.log_config_fingerprint(OLD.fingerprint));
    END IF;
    IF TG_OP <> 'DELETE' THEN
        PERFORM op.log_change('config.published', NULL, op.log_config_fingerprint(NEW.fingerprint));
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER log_change AFTER INSERT OR UPDATE OR DELETE ON op.config_versions
    FOR EACH ROW EXECUTE FUNCTION op.log_config();

--    A masked bridge call: who began it, and how it ended.
CREATE FUNCTION op.log_bridge_call() RETURNS trigger
LANGUAGE plpgsql
SET search_path = op, pg_temp
AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        PERFORM op.log_change('bridge.call_started', NEW.incident_id, jsonb_build_object('call', NEW.id, 'party', NEW.initiated_by));
    END IF;
    IF NEW.ended_at IS NOT NULL THEN -- also a call that somebody at a terminal adds when it is over
        PERFORM op.log_change('bridge.call_ended', NEW.incident_id, jsonb_build_object('call', NEW.id, 'party', NEW.initiated_by, 'result', NEW.result));
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER log_start AFTER INSERT ON op.bridge_calls
    FOR EACH ROW EXECUTE FUNCTION op.log_bridge_call();
CREATE TRIGGER log_end AFTER UPDATE ON op.bridge_calls
    FOR EACH ROW WHEN (OLD.ended_at IS NULL AND NEW.ended_at IS NOT NULL) EXECUTE FUNCTION op.log_bridge_call();

--    A coordinator's line: each time Sauti set out to ring it, about which
--    escalations (up to "seq"), and each acknowledgement. The row keeps only the
--    latest escalation that was acknowledged. So "again" says that this went no
--    further than the acknowledgement before it: that escalation once more, or an
--    earlier one. It is not known here whether the phone rang. Only a new time is
--    a ring or an acknowledgement, because Sauti's functions always set it.
CREATE FUNCTION op.log_coordinator_call() RETURNS trigger
LANGUAGE plpgsql
SET search_path = op, pg_temp
AS $$
DECLARE -- OLD is null on an insert
    v_rung  boolean := NEW.last_call_at IS NOT NULL AND NEW.last_call_at IS DISTINCT FROM OLD.last_call_at;
    v_acked boolean := NEW.acknowledged_at IS NOT NULL AND NEW.acknowledged_at IS DISTINCT FROM OLD.acknowledged_at;
BEGIN
    IF v_rung THEN
        PERFORM op.log_change('coordinator.call_started', NEW.incident_id, jsonb_build_object('seq', NEW.rung_seq, 'call', NEW.calls));
    END IF;
    IF v_acked THEN
        PERFORM op.log_change('coordinator.acknowledged', NEW.incident_id, jsonb_build_object('seq', NEW.acked_seq,
            'again', NEW.acked_seq <= coalesce(OLD.acked_seq, 0)));
    END IF;
    -- Whatever these two do not tell, for each column. No function of Sauti does
    -- that: somebody at a terminal. An acknowledgement can set the rings back to 0.
    IF NOT v_acked AND (NEW.acked_seq, NEW.acknowledged_at) IS DISTINCT FROM (coalesce(OLD.acked_seq, 0), OLD.acknowledged_at)
       OR NOT v_rung AND NEW.rung_seq IS DISTINCT FROM OLD.rung_seq
       OR NOT v_rung AND (NEW.calls, NEW.last_call_at) IS DISTINCT FROM (OLD.calls, OLD.last_call_at)
          AND NOT (v_acked AND NEW.calls = 0 AND NEW.last_call_at IS NULL) THEN
        PERFORM op.log_change('coordinator.changed', NEW.incident_id, jsonb_build_object('seq', NEW.rung_seq, 'call', NEW.calls, 'acked', NEW.acked_seq));
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER log_insert AFTER INSERT ON op.coordinator_calls
    FOR EACH ROW EXECUTE FUNCTION op.log_coordinator_call();
CREATE TRIGGER log_update AFTER UPDATE ON op.coordinator_calls
    FOR EACH ROW WHEN (OLD IS DISTINCT FROM NEW) EXECUTE FUNCTION op.log_coordinator_call();

--    Responders who went on or off duty, or were put on or off. Also what they do
--    themselves, by code or by phone: Sauti cannot tell that from a program that
--    does it in their name. "source" is what the caller of the function said.
CREATE FUNCTION op.log_duty() RETURNS trigger
LANGUAGE plpgsql
SET search_path = op, pg_temp
SET timezone = 'UTC'
AS $$
DECLARE
    v_row op.availability := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
BEGIN
    PERFORM op.log_change('responder.duty_set', NULL, jsonb_build_object('responder', v_row.responder_id, 'change', lower(TG_OP),
        'from', lower(v_row.period), 'until', upper(v_row.period), 'source', v_row.source));
    RETURN NULL;
END
$$;
CREATE TRIGGER log_change AFTER INSERT OR DELETE ON op.availability
    FOR EACH ROW EXECUTE FUNCTION op.log_duty();
--    Sauti notes in the same row that it reminded the responder: no change of duty.
CREATE TRIGGER log_update AFTER UPDATE ON op.availability
    FOR EACH ROW WHEN ((OLD.responder_id, OLD.period, OLD.source) IS DISTINCT FROM (NEW.responder_id, NEW.period, NEW.source))
    EXECUTE FUNCTION op.log_duty();

-- 3. No way around the entries: TRUNCATE runs no row trigger, and Sauti never
--    deletes a call.
CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.responders FOR EACH STATEMENT EXECUTE FUNCTION op.append_only();
CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.availability FOR EACH STATEMENT EXECUTE FUNCTION op.append_only();
CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.config_versions FOR EACH STATEMENT EXECUTE FUNCTION op.append_only();
CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.bridge_calls FOR EACH STATEMENT EXECUTE FUNCTION op.append_only();
CREATE TRIGGER no_truncate BEFORE TRUNCATE ON op.coordinator_calls FOR EACH STATEMENT EXECUTE FUNCTION op.append_only();
CREATE TRIGGER no_delete BEFORE DELETE ON op.bridge_calls FOR EACH ROW EXECUTE FUNCTION op.append_only();
CREATE TRIGGER no_delete BEFORE DELETE ON op.coordinator_calls FOR EACH ROW EXECUTE FUNCTION op.append_only();
--    A row stays about the same responder or incident, and a call that ended stays
--    as it ended.
CREATE TRIGGER fixed BEFORE UPDATE ON op.responders
    FOR EACH ROW WHEN ((OLD.id, OLD.created_at) IS DISTINCT FROM (NEW.id, NEW.created_at)) EXECUTE FUNCTION op.append_only();
CREATE TRIGGER fixed BEFORE UPDATE ON op.availability
    FOR EACH ROW WHEN (OLD.responder_id <> NEW.responder_id) EXECUTE FUNCTION op.append_only();
CREATE TRIGGER fixed BEFORE UPDATE ON op.bridge_calls
    FOR EACH ROW WHEN (OLD.ended_at IS NOT NULL OR (OLD.answered_at IS NOT NULL AND OLD.answered_at IS DISTINCT FROM NEW.answered_at)
                       OR (OLD.id, OLD.incident_id, OLD.initiated_by, OLD.started_at) IS DISTINCT FROM (NEW.id, NEW.incident_id, NEW.initiated_by, NEW.started_at))
    EXECUTE FUNCTION op.append_only();
CREATE TRIGGER fixed BEFORE UPDATE ON op.coordinator_calls
    FOR EACH ROW WHEN (OLD.incident_id <> NEW.incident_id) EXECUTE FUNCTION op.append_only();

-- 4. sautictl verify-coverage reads this log too. As in 0054 in all else.
CREATE OR REPLACE VIEW op.audit_records AS
    SELECT id, recorded_at AS at, type, incident_id AS inc, staff_id AS staff, logic_version AS logic, payload_salt AS salt, payload
      FROM op.incident_events
    UNION ALL
    SELECT id, recorded_at, type, incident_id, NULL, NULL, payload_salt, payload FROM op.control_changes
    UNION ALL
    SELECT event_id, occurred_at, event_type, incident_id, staff_id, NULL, payload_salt, payload FROM op.console_audit_events
    UNION ALL
    SELECT id, revealed_at, 'privacy.phone_revealed', incident_id, staff_id, NULL, payload_salt, jsonb_build_object('reason', reason)
      FROM op.reveal_log
    UNION ALL
    SELECT id, recorded_at, 'dispatch.' || action, NULL, staff_id, NULL, payload_salt,
           jsonb_strip_nulls(jsonb_build_object('reason', reason, 'failures', failures, 'window', window_size))
      FROM op.dispatch_control_log;

CREATE OR REPLACE FUNCTION op.written_with(p_row uuid) RETURNS TABLE (tx xid, id uuid, at timestamptz, type text, inc uuid)
LANGUAGE sql STABLE
SET search_path = op, pg_temp
AS $$
    SELECT o.xmin, r.id, r.at, r.type, r.inc FROM op.outbox o CROSS JOIN LATERAL (
        SELECT id FROM op.incident_events WHERE xmin = o.xmin
        UNION ALL SELECT id FROM op.control_changes WHERE xmin = o.xmin
        UNION ALL SELECT event_id FROM op.console_audit_events WHERE xmin = o.xmin
        UNION ALL SELECT id FROM op.reveal_log WHERE xmin = o.xmin
        UNION ALL SELECT id FROM op.dispatch_control_log WHERE xmin = o.xmin) w JOIN op.audit_records r ON r.id = w.id
     WHERE o.id = p_row
$$;

REVOKE ALL ON FUNCTION op.log_change(text, uuid, jsonb), op.log_config_fingerprint(text), op.log_responder(), op.log_duty(), op.log_config(), op.log_bridge_call(), op.log_coordinator_call() FROM PUBLIC;
