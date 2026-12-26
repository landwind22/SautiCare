# internal/emslink

The messages of the proposed link with 912 and with a facility's module, their checks, and the step that derives them from an incident's event log.

- **Contract:** `api/ems/v1/openapi.yaml`. `contract_test.go` fails when the code and the contract differ.
- **Constraints:** no telephone number, name or free text, in either direction. 912 decides about ambulances. The context never imports `internal/platform` (archcheck R1). `Journal` keeps messages in memory only: a table needs the DPO's approval.
- **Decision:** [ADR-0062](../../docs/adr/ADR-0062-ems-link-contract-and-sandbox.md).
