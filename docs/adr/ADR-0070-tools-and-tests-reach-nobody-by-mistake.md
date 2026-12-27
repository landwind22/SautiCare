---
status: accepted
date: 2026-12-27
decision-makers: Sauti engineering (repository owner)
consulted: the November 2026 UX audit (F-31, F-34, F-41 to F-43, F-48 to F-50, F-62 to F-66, F-70, F-71, F-73); ADR-0014; ADR-0026; ADR-0067
informed: Principal Investigator, Medical Director, Data Protection Officer, coordinators, technical operator
---
# ADR-0070: A slip reaches nobody, and a text says only what is true

## Context and Problem Statement

The November 2026 audit found places where one wrong line in a file or one wrong key does harm that nobody notices:

- An operator picks `dispatch suspend` from the shell's history instead of `resume`. Every new alert stops at once.
- A test host has the live SMS key. Real people get placeholder wording.
- Africa's Talking assigns a code that is not `*384*1#`. Three texts still tell responders to dial `*384*1#`.
- A responder's insurance lapses. Their menu says "available until 18:00", and no alert ever comes.

How does Sauti make each of these either impossible or plain to see, without new wording that nobody has approved?

## Decision Drivers

* Dispatch comes first (Build Prompt §3 rule 14).
* A check that runs when a process starts is better than one that a person must remember.
* The Principal Investigator approves wording. An operator changes a number.

## Decision Outcome

**What people dial is in one file.** `config/front-door.yaml` holds the USSD code and the free number. A text names them as `{code}` and `{number}`. A text with a typed code or number is refused. intake-gw does not start if it does not serve that code. In production, ivr-controller does not start if it shows another number to the people it calls. The file is not gated, because a network assigns the code. The wording around it is gated.

**A test system reaches nobody.** Outside production, SMS goes only to Africa's Talking's sandbox, as its `sandbox` user, or to a fake on the same machine. In production the opposite holds: dispatch-worker does not start with the settings of the sandbox or a fake, or without a key or a sender ID. Only a real message can show that the account delivers. ivr-controller does not start with a recording missing.

**Outbound HTTP never carries a secret or a number in clear.** The one HTTP client that Sauti uses refuses plain `http`, except to the same machine. It checks each hop, so a redirect cannot get around it. TLS for the stores is a separate item, and still open (P0). Every `--dsn` of `sautictl` falls back to `SAUTI_DSN`, so that no password has to be on a command line. The development commands' `--admin-dsn`, and the `--lookup-dsn` of `responder import`, do not.

**The operator confirms.** `dispatch suspend`, `dispatch resume` and `incident split` ask for the word to be typed. Where nobody is at a terminal, they need `--yes`. If dispatch is already in that state, the command says so, says whose decision stands, and says that this one is not in the register. A confirmation counts for the decision that the operator was shown: if another came while they typed, nothing changes, so an approval never clears a later suspension. `gazetteer load --dry-run` does every write and check, and takes them back.

**The responder's menu tells the truth.** Its first screen says until when the responder is on duty, that they are off duty, or that no alert reaches them because a certificate, insurance or the kit check has lapsed (`alerts_paused`, a placeholder text). It does not say that dispatch as a whole is suspended. A responder refused for a lapsed certificate reads the same. Before, they read "no longer needed", which was false.

**Gates that wear out are renewed.** Dependabot opens updates monthly, a week after a release at the earliest, and security updates at once. The responder menu and the delivery reports are fuzzed. A `planned:` proof for a merged milestone fails the build.

## Considered Options

* **Refuse at start, ask at the terminal, and keep one source for each fact, as above** (chosen).
* **Take the code in the texts from an environment variable of each process.** Rejected: two processes could then disagree, which is the fault to remove.
* **Let a test system text a list of allowed numbers.** Rejected for now: it needs somebody to keep that list, and a wrong line in it texts a stranger. A pilot with real phones needs its own decision.
* **Ask for confirmation on every command that writes.** Rejected: `gazetteer load` and `migrate` run in scripts, and a repeat of either changes nothing.

## Consequences

* Good: a new code or number is one line in `front-door.yaml`, and `SAUTI_USSD_SERVICE_CODES` or the caller ID with it. A process that disagrees with the texts does not start.
* Good: a monitor can read `sautictl dispatch status --json`.
* Bad: binaries and configuration are one release, and go back together. A new binary needs `front-door.yaml`, and an old one refuses `{code}` and `{number}` in a text message.
* Bad: an error in `front-door.yaml` stops every process at its next start, the audit relay included, as an error in any other configuration file does. CI loads the files of every change.
* Bad: a script that calls `dispatch suspend`, `dispatch resume` or `incident split` must now pass `--yes`.
* Bad: an Asterisk on another host needs `https` for ARI. On the same host nothing changes.
* Bad: Sauti cannot text a real phone at all until production is approved. A test with real phones and an approved text would need a new decision.
* Neutral: a responder whose check has lapsed can still switch themselves on duty, and is then told that no alerts come. Whether to refuse instead is for the coordinator lead.
* Not decided here: the order of ward and landmark in a text differs between USSD and SMS (F-42). The Principal Investigator approves the wording.

## Confirmation

- The traceability table "A slip reaches nobody, and a text says only what is true (ADR-0070)" names the test of each point ([traceability.md](../traceability.md)).
- CI runs those tests on every change, and fuzzes the menu and the delivery reports every night.
- **Not tested:** a real SMS account, real recordings and a real terminal on a server. They need P0.
