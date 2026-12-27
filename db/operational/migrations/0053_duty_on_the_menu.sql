-- The responder menu says whether alerts reach a responder who is on duty
-- (F-31, F-43; ADR-0070): not once their certificate, insurance or kit check
-- has lapsed.
GRANT EXECUTE ON FUNCTION op.responder_eligible_now(uuid) TO op_intake;
