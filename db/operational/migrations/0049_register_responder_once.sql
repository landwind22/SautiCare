-- Registers a responder unless the number is registered already (ADR-0063). Two
-- imports, or an import and another registration, could both find a number free
-- and both register it. The menu then refuses the number as ambiguous. The lock
-- conflicts with every insert into the registry, so the check and the insert are
-- one step. Reads go on. p_lookup holds the keyed hashes of the number under the
-- current and the previous key.
CREATE FUNCTION op.register_responder_once(
    p_id uuid, p_role text, p_name_ct bytea, p_name_key_id text, p_phone_ct bytea, p_phone_key_id text,
    p_phone_mac bytea, p_phone_mac_key_id text, p_ward text, p_stage text, p_lookup bytea[]
) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = op, pg_temp
AS $$
BEGIN
    LOCK TABLE op.responders IN SHARE ROW EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM op.responders r
                WHERE r.phone_mac = ANY (p_lookup || p_phone_mac) AND r.status <> 'retired') THEN
        RETURN false;
    END IF;
    -- No gate is open: training, insurance and kit are checked afterwards.
    PERFORM op.register_responder(p_id, p_role, p_name_ct, p_name_key_id, p_phone_ct, p_phone_key_id, p_phone_mac,
                                  p_phone_mac_key_id, p_ward, p_stage, NULL, NULL, false, false);
    RETURN true;
END
$$;

REVOKE ALL ON FUNCTION op.register_responder_once(uuid, text, bytea, text, bytea, text, bytea, text, text, text, bytea[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION op.register_responder_once(uuid, text, bytea, text, bytea, text, bytea, text, text, text, bytea[]) TO op_console;
