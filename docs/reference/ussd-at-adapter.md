# Africa's Talking USSD adapter

**Type:** Reference (Diátaxis) · **Code:** `internal/platform/africastalking/ussd.go` · **Runbook:** [intake-gateway-errors](../runbooks/intake-gateway-errors.md)

## Contract

- **Route:** `POST /v1/ussd/at/{token}` on the intake-gw listener, behind HAProxy.
- **Request:** `application/x-www-form-urlencoded` with these fields:
  - `sessionId`
  - `serviceCode`
  - `phoneNumber`
  - `text`: every input so far, joined with `*`; empty on the first request
  - `networkCode`: MCC+MNC, e.g. `64110` for MTN Uganda or `64101` for Airtel Uganda (not yet confirmed by Africa's Talking)
- **Response:** HTTP 200, `text/plain; charset=utf-8`. The body is `CON <screen>` to continue or `END <screen>` to finish.

## Security (Africa's Talking does not sign callbacks)

| Check | Failure |
|---|---|
| Secret path token, compared in constant time; at least 24 characters | 404, indistinguishable from a missing route |
| `serviceCode` in `SAUTI_USSD_SERVICE_CODES` | 403 |
| Content type must be form-encoded | 415 |
| Body ≤ 8 KiB | 413 |
| Source IP in the aggregator allowlist | enforced at HAProxy and nftables (P0) |

Once the token and service code show the request is ours, nothing else is answered with a 4xx: the caller always gets a screen (fail safe to a human, rule 3.14).

| Authenticated request with… | Answer |
|---|---|
| malformed form encoding, missing or invalid `sessionId`, or `text` over 1024 characters or containing line breaks | `END` with the internal-error copy (the free voice line) |
| an unparseable or withheld `phoneNumber` | processed normally with an **unknown** phone; dispatch proceeds on location |

## Who gets which screens

Callers and responders dial the same code ([ADR-0067](../adr/ADR-0067-one-code-and-one-number.md)). `internal/platform/wiring/frontdoor.go` decides on each callback:

| Number, and session | Screens |
|---|---|
| not a registered responder, or withheld | Tool 1 |
| a registered responder | the responder menu; key `4` starts Tool 1 |
| a session that has begun Tool 1 | Tool 1 until it ends |
| the lookup fails or takes over 250 ms, first screen | Tool 1 |
| the same, later in a responder's menu | `END` with the internal-error copy (the free voice line) |

## Behaviour

- **Idempotency.** The reply to each callback is stored in `op.ussd_steps` under a keyed HMAC of `(provider, sessionId, text)` (never a plain hash: the text can hold a callback number; ADR-0021), and the first stored reply wins. A retried or concurrent duplicate callback gets the stored screen; event appends are idempotent on their keys. The responder menu stores no screens: it answers a repeated callback from what was recorded before the session's own answer ([ADR-0075](../adr/ADR-0075-a-repeated-callback-means-the-same-thing.md)).
- **One number for each dial.** Both rely on a new `sessionId` for each dial, and on the same one in every callback of that dial. No real line has confirmed this yet. Test it before go-live.
- **Budget.** Each callback has 800 ms end to end (spec §7.5, p99 under 1 s). No external call happens on this path.
- **Fail safe.** Any internal error returns `END` with the internal-error copy, which gives the free voice line, and is logged with the session correlation value only.
- **Logs.** The raw `sessionId` is never logged (it is caller-controlled text). Log lines carry `session`: a keyed HMAC-SHA-256 of it under a random key drawn when the handler starts, hex-truncated to 16 characters. It correlates the lines of one session within one process lifetime only. An invalid `networkCode` (not 5–6 digits) is dropped: passed to intake and logged as empty.
- **Metrics.** `sauti_ussd_callbacks_total`, `sauti_ussd_voice_fallback_total`, `sauti_ussd_menu_failures_total`, `sauti_ussd_rejected_total` (refused by one of the checks above, so the caller got no answer), `sauti_ussd_wrong_token_total` (no right token: counted there and nowhere else) and `sauti_ussd_callback_duration_seconds` have no phone-number or path-token labels. Alerts: `SautiUSSDVoiceFallbackHigh`, `SautiUSSDVoiceFallbackLowVolume`, `SautiUSSDCallbacksRefused`, `SautiUSSDLatencyHigh`, `SautiResponderMenuFailing`.
- **Scope (M1).** The first callback of a new incident opens it and shows screen 1. A redial within the resume window resumes the incident at its first unanswered screen ([tool1-flow.md](tool1-flow.md)). Later callbacks carry the remaining Tool 1 screens. The adapter only translates; `intake.Service` decides.
- **Screen length.** Every catalogue screen, rendered, must fit the configured limit (160 by default). `internal/intake/machine_test.go::TestEveryRenderedScreenFitsLimitAndGSM7` fails the build otherwise.
