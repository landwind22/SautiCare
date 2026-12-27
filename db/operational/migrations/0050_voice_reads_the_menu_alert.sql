-- One toll-free number (ADR-0067): a responder who missed Sauti's call and
-- rings back reaches ivr-controller, which tells them that an alert is
-- waiting on the USSD code. Both read this function, so the voice line names
-- an alert exactly when the menu can still answer it. Voice changes nothing
-- here: a caller ID can be forged.
GRANT EXECUTE ON FUNCTION op.responder_menu_alert(bytea, uuid) TO op_ivr;
