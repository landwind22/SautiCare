# Runbook: Load or correct the gazetteer

| Field | Value |
|---|---|
| Owner | Field Coordinator (content) with the technical operator (load) |
| Severity | SEV-3 (planned change) |
| Alert / trigger | new or corrected ward and landmark lists; intake-gw refusing to start with `opstore: no gazetteer loaded` |
| Last reviewed: | 2026-12-27 |
| Last drilled | not yet drilled |
| Drill every | 90 days (lab); production hardware drills wait for P0 |

## Summary
Ward menus (screen 6), landmark menus (screen 7) and free-text matching come from a versioned gazetteer. A loaded version can never be edited in place: a correction is a new version, and during the study window a deviation record.

## Triggers and detection
- Mobilisation delivers the agreed per-ward landmark lists and GPS points.
- A ward reports a wrong or missing landmark.
- intake-gw fails at start-up because no version is loaded.
- A new release spells aliases in another way (`ng'`, `ng’` and `ŋ` are one letter since migration 0052). After such a release, load the same file once with `--dry-run`. If it says that aliases are stored in an older spelling, give the file a new version and load it. Until then, those names are matched less well, and more callers are rung back about the place. The same holds the other way: an older release that takes over again matches the names of the new version less well. Load the version that was in force before, under a new version name, with the `sautictl` of that release.

## Impact
No dispatch-path impact while the version in force stays loaded. A wrong landmark sends responders to the wrong zone. The `needs_location_callback` fallback covers free text only, not a wrong menu entry.

## Diagnosis
1. Version in force: `SELECT version, effective_from FROM op.config_versions WHERE kind = 'gazetteer' ORDER BY effective_from DESC LIMIT 1;`
2. Validate the file without a database: `go test ./internal/location/ -run TestRepositoryGazetteer`.

## Mitigation
1. Edit `config/gated/gazetteer.yaml` and give it a **new `version`**. Set `status: approved` only when the lists are agreed with ward leadership. At most eight wards: wards 1–8 and "Somewhere else" fill the single-digit ward menu, and a file with more is refused. So is a file in which two landmarks of one ward have the same name or alias, whatever the capitals, the accents and the kind of apostrophe: a caller who types that name could mean either. A version that was loaded before this rule is not checked again, so load the file with `--dry-run` once after the update to this release. console-api reads its own copy of the file at `config/gated/gazetteer.yaml` and does not start with one that is refused: correct that copy too. To take a landmark out of the menu, take away its `menu` number, number the others from 1 without a gap, and leave the landmark in the file. Each ward needs at least one landmark in its menu.
2. Run `go test ./internal/intake/ -run TestEveryRenderedScreenFitsLimitAndGSM7`: every ward's landmark menu must fit the operator limit in both languages. Then prepare the recordings. In production ivr-controller does not start with a gazetteer in force that needs a recording it does not have.
   - Take a checkout that no program runs from, with the edited gazetteer and the rest of the configuration that ivr-controller uses (`SAUTI_CONFIG_DIR`). Load that same file in step 4. Run `go test ./internal/platform/ivr -run TestPromptCatalogueIsComplete -update`. Each line that it adds to `telephony/prompts/catalogue.yaml` is a recording to make. A ward or landmark that has a new name and its old ID adds no line: make its recordings again as well, or calls go on saying the old name.
   - Copy the new `telephony/prompts/catalogue.yaml` to a folder on the Asterisk host. There, list what it needs and `SAUTI_SOUNDS_DIR` does not have. The list is complete only if its last line is `checked`. Make each of these too, because ivr-controller in production needs a file for every line of the catalogue:

     ```bash
     CATALOGUE=<path of the copy>
     (
       ids=$(sed -n 's/^ *- //p' "$CATALOGUE") && test -n "$ids" && test -d "$SAUTI_SOUNDS_DIR" || exit 1
       for id in $ids; do
         find -L "$SAUTI_SOUNDS_DIR/$(dirname "$id")" -maxdepth 1 -type f -name "$(basename "$id").*" -size +0 2>/dev/null | grep -q . || echo "$id"
       done
       echo checked
     )
     ```
   - The command also sets `status: placeholder`. When the new recordings are approved, set it to `recorded`: ivr-controller does not start in production otherwise.
   - Put nothing in place before step 4. A new name under an old ID would be spoken while every screen still shows the old one.
   - The recordings of a landmark that has left the menu stay in `SAUTI_SOUNDS_DIR` for as long as the landmark is in the file: a caller can still type its name, and a call about that report then says it. The prompt catalogue no longer lists these recordings, so check yourself that the files are there.
3. During the study window: add the amendment record, and record a deviation for the correction.
4. Check it against the database first with `--dry-run`, which writes nothing. Then switch at a quiet hour:
   - Tell the coordinators, and name who watches the escalations on the console. Read the metric `sauti_ivr_handovers_unrecorded` of every ivr-controller, and wait until it is 0: until then that ivr-controller holds an escalation that is stored nowhere else. Then stop every ivr-controller, and look for `ivr hand-over escalation lost` in its log. If the line is there, record that escalation as in [ivr-controller-down.md](ivr-controller-down.md), "A lost hand-over escalation". Until ivr-controller runs again, Asterisk puts callers through to the coordinators, and no escalation and no alert rings a phone.
   - Put the new recordings in `SAUTI_SOUNDS_DIR` and the new catalogue where ivr-controller reads it (`SAUTI_PROMPTS_CATALOGUE`). Keep the old ones.
   - Load the file, as the operational store owner: `sautictl gazetteer load --file config/gated/gazetteer.yaml --dsn <owner DSN>`. Loading the same version again is a no-op; different content under a loaded version is refused, and so is any row inserted by hand under a published version (`gazetteer is frozen`).
   - If the load reports an error, look which version is in force (Diagnosis step 1): a connection can break after the load has taken effect. If it is the old one, put the old recordings and catalogue back. If it is the new one, go on.
5. At once, whichever version is in force, start ivr-controller and restart intake-gw and dispatch-worker, so they take the new snapshot (ivr-controller runs Tool 1 on the voice line and speaks wards and landmarks on alert calls). In production each refuses a gazetteer whose status is not `approved`.
6. Check that every active responder can still be placed: dispatch finds a responder by their stage's zone in the version in force (Diagnosis step 1), and new registrations are refused unless the stage is in the responder's ward in that version. As `op_readonly`, list the responders that this version cannot place. Each one is never alerted until re-registered at a stage of this version, so tell the coordinator lead.

   ```sql
   SELECT r.id, r.role, r.ward, r.stage FROM op.responders r
    WHERE r.status = 'active' AND NOT EXISTS (
          SELECT 1 FROM op.stages s WHERE s.version = '<version in force>' AND s.id = r.stage AND s.ward_id = r.ward);
   ```

## Escalation
Field Coordinator and PI for any correction during the window (deviation record).

## Verification
intake-gw's and dispatch-worker's start-up logs show `gazetteer=<new version>`; a test call shows the corrected menu; the query in Mitigation step 6 returns no row.

## References
ADR-0020; `docs/reference/tool1-flow.md`; Build Prompt §9, §12.
