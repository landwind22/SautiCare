# cmd/ems-link

The laboratory side of the proposed link with 912. `demo` walks one synthetic incident through the contract. `sandbox` serves the contract on this computer for a partner's developer.

- **Decision:** [ADR-0062](../../docs/adr/ADR-0062-ems-link-contract-and-sandbox.md). **Reference:** [`docs/reference/ems-link.md`](../../docs/reference/ems-link.md).
- **Owner:** the repository owner (`*` in `.github/CODEOWNERS`).
- **Constraints:** it reads no Sauti database, contacts no other system, listens on loopback only, and refuses production. Neither the Ministry of Health nor 912 has agreed to the contract.
