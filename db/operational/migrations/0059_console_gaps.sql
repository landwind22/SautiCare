-- Three things that the runbooks ask of a coordinator and the console could
-- not do (docs/reference/design-changes.md, "What is still open").
--
--  1. A health centre that answers by phone acknowledges the case to a person,
--     and nothing recorded it: Sauti went on calling the next centre.
--  2. The caller can give another number to be called back on (screen 8). The
--     console showed only the number that they rang from.
--  3. Search needs no change here: op.incidents has an index on the reference.
--
-- And two for the sign-in: which of these sign-ins are still open, and a sign-out
-- that comes while a sign-in is on its way back.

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

-- A centre can answer after its time, when the next one has the request already.
-- That one is then not called and gets no SMS any more. As in 0022 in all else.
CREATE OR REPLACE FUNCTION op.begin_forward_attempt(p_incident uuid, p_facility text, p_channel text)
RETURNS TABLE (attempt_id uuid, fresh boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
DECLARE
    v_id    uuid;
    v_state text;
BEGIN
    -- Only for an incident still open. FOR SHARE orders the claim against a
    -- closure or merge (op.append_event_core locks the incident FOR UPDATE):
    -- one committing first is seen here, one starting later waits for this.
    SELECT i.state INTO v_state FROM op.incidents i WHERE i.id = p_incident FOR SHARE;
    IF v_state IS NULL OR v_state IN ('closed', 'merged') THEN
        RETURN QUERY SELECT NULL::uuid, false;
        RETURN;
    END IF;
    -- Only a recorded forward that is still open (awaiting acknowledgement):
    -- one that timed out has been handed to the next facility.
    IF NOT EXISTS (SELECT 1 FROM op.forwards f
                    WHERE f.incident_id = p_incident AND f.facility_id = p_facility
                      AND f.acknowledged_at IS NULL AND f.timed_out_at IS NULL) THEN
        RETURN QUERY SELECT NULL::uuid, false;
        RETURN;
    END IF;
    IF EXISTS (SELECT 1 FROM op.forwards f WHERE f.incident_id = p_incident AND f.acknowledged_at IS NOT NULL) THEN
        RETURN QUERY SELECT NULL::uuid, false;
        RETURN;
    END IF;
    INSERT INTO op.forward_attempts (id, incident_id, facility_id, channel) VALUES (uuidv7(), p_incident, p_facility, p_channel)
    ON CONFLICT ON CONSTRAINT forward_attempts_incident_id_facility_id_channel_key DO NOTHING
    RETURNING id INTO v_id;
    IF v_id IS NOT NULL THEN
        RETURN QUERY SELECT v_id, true;
        RETURN;
    END IF;
    RETURN QUERY SELECT x.id, false FROM op.forward_attempts x
                  WHERE x.incident_id = p_incident AND x.facility_id = p_facility AND x.channel = p_channel;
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

-- Each console-api counts the sign-ins that a network has begun on it. Another
-- instance may have finished some of them, and only this table knows.
CREATE FUNCTION op.open_console_pending_auths(p_state_hashes bytea[]) RETURNS SETOF bytea
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
    SELECT p.state_hash FROM op.console_pending_auth p
     WHERE p.state_hash = ANY (p_state_hashes) AND p.expires_at > clock_timestamp();
$$;

REVOKE ALL ON FUNCTION op.open_console_pending_auths(bytea[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.open_console_pending_auths(bytea[]) TO op_session;

-- A sign-out from the identity provider ended the sessions that it found. A sign-in
-- that was on its way back at that moment had none yet, and then made one that could
-- last for 12 hours. The sign-out is now kept for an hour, and both functions take
-- one lock, so either the sign-out finds the session or the sign-in finds the
-- sign-out. A session ID (sid) never comes back. A sign-out of a whole account names
-- none, so it refuses that person's sign-ins that began before it, and not a new one.
-- A provider can leave the sid out of its ID token. The session then has none, and no
-- sign-out could name it. So one that names a person ends their sessions without a sid.
-- Everything else is as in 0046.
ALTER TABLE op.console_logout_jtis
    ADD COLUMN sid         text        NOT NULL DEFAULT '',
    ADD COLUMN subject     text        NOT NULL DEFAULT '',
    ADD COLUMN received_at timestamptz NOT NULL DEFAULT clock_timestamp();

CREATE OR REPLACE FUNCTION op.apply_console_backchannel_logout(
    p_issuer text, p_jti text, p_sid text, p_subject text, p_expires_at timestamptz
) RETURNS TABLE (recorded boolean, revoked_count int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
DECLARE
    v_now     timestamptz;
    v_issuer  text := coalesce(trim(p_issuer), '');
    v_jti     text := coalesce(trim(p_jti), '');
    v_sid     text := coalesce(trim(p_sid), '');
    v_subject text := coalesce(trim(p_subject), '');
    v_count   int := 0;
BEGIN
    IF v_issuer = '' OR v_jti = '' OR p_expires_at IS NULL THEN
        PERFORM op.reject('backchannel logout requires issuer, jti, and expires_at');
    END IF;
    IF v_sid = '' AND v_subject = '' THEN
        PERFORM op.reject('backchannel logout requires sid or subject');
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('op.console_sign_out'));
    v_now := clock_timestamp();
    DELETE FROM op.console_logout_jtis WHERE expires_at <= v_now;
    INSERT INTO op.console_logout_jtis (issuer, jti, sid, subject, received_at, expires_at)
    VALUES (v_issuer, v_jti, v_sid, v_subject, v_now,
            greatest(p_expires_at, v_now + interval '1 hour'))
    ON CONFLICT (issuer, jti) DO NOTHING;
    IF NOT FOUND THEN
        RETURN QUERY SELECT false, 0;
        RETURN;
    END IF;
    DELETE FROM op.console_sessions
     WHERE (v_sid <> '' AND sid = v_sid)
        OR (v_subject <> '' AND subject = v_subject AND (v_sid = '' OR sid = ''));
    GET DIAGNOSTICS v_count = ROW_COUNT;
    RETURN QUERY SELECT true, v_count;
END
$$;

-- p_began_at has a default, so a console-api from before this migration still works.
-- Its sign-ins count as begun five minutes ago, the longest that one can take. The
-- five seconds are for the clocks of the console's server and of this one.
DROP FUNCTION op.upsert_console_session_v2(bytea, uuid, text, text, text, text, text, timestamptz, text, text[], timestamptz, timestamptz);

CREATE FUNCTION op.upsert_console_session_v2(
    p_id_hash bytea, p_staff_id uuid, p_role text, p_display_name text,
    p_subject text, p_sid text, p_dpop_jkt text,
    p_auth_time timestamptz, p_acr text, p_amr text[],
    p_expires_at timestamptz, p_idle_expires_at timestamptz, p_began_at timestamptz DEFAULT NULL
) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
DECLARE
    v_existing uuid;
    v_now      timestamptz;
    v_idle     timestamptz := least(p_expires_at, coalesce(p_idle_expires_at, p_expires_at));
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('op.console_sign_out'));
    v_now := clock_timestamp();
    IF EXISTS (SELECT 1 FROM op.console_logout_jtis l
                WHERE (l.sid <> '' AND l.sid = p_sid)
                   OR (l.subject <> '' AND l.subject = p_subject AND (l.sid = '' OR coalesce(p_sid, '') = '')
                       AND coalesce(p_began_at, v_now - interval '5 minutes') < l.received_at + interval '5 seconds')) THEN
        RAISE EXCEPTION 'the identity provider has ended this sign-in' USING ERRCODE = 'SA403';
    END IF;
    DELETE FROM op.console_sessions WHERE expires_at <= v_now OR idle_expires_at <= v_now;
    SELECT staff_id INTO v_existing FROM op.console_sessions WHERE id_hash = p_id_hash FOR UPDATE;
    IF FOUND THEN
        IF v_existing <> p_staff_id THEN
            RAISE EXCEPTION 'console session hash belongs to another staff member' USING ERRCODE = 'SA409';
        END IF;
        UPDATE op.console_sessions
           SET last_seen_at    = v_now,
               expires_at      = p_expires_at,
               idle_expires_at = v_idle,
               auth_time       = coalesce(p_auth_time, auth_time),
               acr             = coalesce(p_acr, acr),
               amr             = coalesce(p_amr, amr),
               sid             = coalesce(p_sid, sid),
               subject         = coalesce(p_subject, subject)
         WHERE id_hash = p_id_hash;
        RETURN;
    END IF;
    INSERT INTO op.console_sessions (
        id_hash, staff_id, role, display_name, subject, sid, dpop_jkt,
        auth_time, acr, amr, created_at, last_seen_at, expires_at, idle_expires_at
    )
    VALUES (
        p_id_hash, p_staff_id, p_role, p_display_name, coalesce(p_subject, ''), coalesce(p_sid, ''),
        coalesce(p_dpop_jkt, ''), p_auth_time, coalesce(p_acr, ''), coalesce(p_amr, '{}'),
        v_now, v_now, p_expires_at, v_idle
    );
END
$$;

REVOKE ALL ON FUNCTION op.upsert_console_session_v2(bytea, uuid, text, text, text, text, text, timestamptz, text, text[], timestamptz, timestamptz, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.upsert_console_session_v2(bytea, uuid, text, text, text, text, text, timestamptz, text, text[], timestamptz, timestamptz, timestamptz) TO op_session;
