# cmd/ems-link

The laboratory side of the proposed link with 912, with synthetic data only.

- `demo` plays two emergencies through every message. `sandbox` serves the contract for a partner's developer. `desk` is a page on which staff practise the part of the 912 desk.
- **Decision:** [ADR-0062](../../docs/adr/ADR-0062-ems-link-contract-and-sandbox.md). **Reference:** [`docs/reference/ems-link.md`](../../docs/reference/ems-link.md).
- **Owner:** the repository owner (`*` in `.github/CODEOWNERS`).
- **Constraints:** it reads no Sauti database, contacts no other system, listens on loopback only, and refuses production. Neither the Ministry of Health nor 912 has agreed to the contract.
- **Browser tests of the desk:** `pnpm --dir web/console test:desk`. CI runs them in `scripts/ci/a11y.sh`.
