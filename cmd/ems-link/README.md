# cmd/ems-link

The laboratory side of the proposed link with 912, for development and test systems only.

- `demo` plays two emergencies through every message. `sandbox` serves the contract for a partner's developer. `desk` is a page on which staff practise the part of the 912 desk. `serve` feeds the contract from the operational store, read-only.
- **Decisions:** [ADR-0062](../../docs/adr/ADR-0062-ems-link-contract-and-sandbox.md), [ADR-0063](../../docs/adr/ADR-0063-three-ways-to-work-with-912.md). **Reference:** [`docs/reference/ems-link.md`](../../docs/reference/ems-link.md).
- **Owner:** the repository owner (`*` in `.github/CODEOWNERS`).
- **Constraints:** only `serve` reads a Sauti database, as `op_readonly`. The command contacts no other system, listens on loopback only, and refuses production. Neither the Ministry of Health nor 912 has agreed to the contract.
- **Browser tests of the desk:** `pnpm --dir web/console test:desk`. CI runs them in `scripts/ci/a11y.sh`.
