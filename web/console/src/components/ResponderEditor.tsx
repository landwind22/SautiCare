import { type Timestamp, timestampFromDate } from "@bufbuild/protobuf/wkt";
import { useMutation } from "@tanstack/react-query";
import { useState } from "react";
import type { ResponderSummary } from "../gen/sauti/v1/console_pb";
import { consoleClient } from "../lib/client";
import { dateInputEAT, parseDateInputEAT } from "../lib/format";
import { shortId } from "../lib/ids";
import { labelFor, labelInline } from "../lib/labels";
import { Button } from "../ui/Button";
import { ConfirmDialog, Dialog } from "../ui/Dialog";
import { CheckboxField, SelectField, TextField } from "../ui/Field";
import { OutcomeNotice, useOutcome } from "../ui/Notice";

const STATUS_OPTIONS = ["active", "suspended", "retired"].map((value) => ({
  value,
  label: labelFor(value),
}));

const CADRE_OPTIONS = [
  { value: "", label: "Unset" },
  ...["vht", "transporter", "urcs", "chew", "emt"].map((value) => ({
    value,
    label: labelFor(value),
  })),
];

/** Sends the stored time back untouched unless the date was edited. */
function editedDate(
  input: string,
  stored: Timestamp | undefined,
  edge: "start" | "end",
): Timestamp | undefined {
  if (input === dateInputEAT(stored)) return stored;
  const date = parseDateInputEAT(input, edge);
  return date ? timestampFromDate(date) : undefined;
}

interface ResponderEditorProps {
  responder: ResponderSummary;
  onClose: () => void;
  onSaved: () => void;
}

export function ResponderEditor({ responder, onClose, onSaved }: ResponderEditorProps) {
  const [certAt, setCertAt] = useState(() => dateInputEAT(responder.certifiedAt));
  const [insUntil, setInsUntil] = useState(() => dateInputEAT(responder.insuredUntil));
  const [kitOk, setKitOk] = useState(responder.kitOk);
  const [status, setStatus] = useState(responder.status);
  const [certUntil, setCertUntil] = useState(() => dateInputEAT(responder.certifiedUntil));
  const [skills, setSkills] = useState(() => responder.skills.join(", "));
  const [scope, setScope] = useState(responder.scopeOfPractice);
  const [cadre, setCadre] = useState(responder.cadreAffiliation);
  const [confirming, setConfirming] = useState(false);
  const outcome = useOutcome(onSaved);
  const name = `${labelFor(responder.role)} ${shortId(responder.id)}`;

  const gatesMut = useMutation({
    mutationFn: async () => {
      const certifiedAt = editedDate(certAt, responder.certifiedAt, "start");
      const insuredUntil = editedDate(insUntil, responder.insuredUntil, "end");
      await consoleClient.setResponderGates({
        responderId: responder.id,
        ...(certifiedAt ? { certifiedAt } : {}),
        ...(insuredUntil ? { insuredUntil } : {}),
        kitOk,
        status,
      });
    },
    onSuccess: () => {
      outcome.succeed("Responder gates saved and audited.");
      onSaved();
    },
    onError: (err) => outcome.fail(err, "Saving the gates"),
  });

  const qualificationsMut = useMutation({
    mutationFn: async () => {
      const certifiedUntil = editedDate(certUntil, responder.certifiedUntil, "end");
      await consoleClient.setResponderQualifications({
        responderId: responder.id,
        ...(certifiedUntil ? { certifiedUntil } : {}),
        skills: skills
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
        scopeOfPractice: scope.trim(),
        cadreAffiliation: cadre.trim(),
      });
    },
    onSuccess: () => {
      outcome.succeed("Responder qualifications saved and audited.");
      onSaved();
    },
    onError: (err) => outcome.fail(err, "Saving the qualifications"),
  });

  return (
    <Dialog
      title={`Update responder ${name}`}
      description="All changes write a verifiable staff-attributed audit entry. Dates are Kampala dates."
      closeLabel="Close responder editor"
      onClose={onClose}
    >
      <OutcomeNotice controls={outcome} />
      <form
        className="space-y-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (status !== "active" && status !== responder.status) setConfirming(true);
          else gatesMut.mutate();
        }}
      >
        <h3 className="font-bold text-ink">Eligibility gates</h3>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <TextField
            label="Certified date"
            type="date"
            value={certAt}
            onChange={(e) => setCertAt(e.target.value)}
          />
          <TextField
            label="Insured until"
            type="date"
            value={insUntil}
            onChange={(e) => setInsUntil(e.target.value)}
          />
          <SelectField
            label="Status"
            options={STATUS_OPTIONS}
            value={status}
            onChange={setStatus}
          />
          <div className="self-end">
            <CheckboxField
              label="Kit verified OK"
              checked={kitOk}
              onChange={(e) => setKitOk(e.target.checked)}
            />
          </div>
        </div>
        <Button type="submit" variant="primary" busy={gatesMut.isPending}>
          Save gates
        </Button>
      </form>

      <form
        className="space-y-3 border-t border-line pt-4"
        onSubmit={(e) => {
          e.preventDefault();
          qualificationsMut.mutate();
        }}
      >
        <h3 className="font-bold text-ink">MoH SP II qualifications (ADR-0047)</h3>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <TextField
            label="Refresher certified until"
            type="date"
            value={certUntil}
            onChange={(e) => setCertUntil(e.target.value)}
          />
          <SelectField
            label="Cadre affiliation"
            options={CADRE_OPTIONS}
            value={cadre}
            onChange={setCadre}
          />
          <TextField
            label="Skills (comma-separated codes)"
            placeholder="first_aid, basic_obstetric"
            value={skills}
            onChange={(e) => setSkills(e.target.value)}
            className="sm:col-span-2"
          />
          <TextField
            label="Scope of practice code"
            placeholder="basic_first_aid"
            value={scope}
            onChange={(e) => setScope(e.target.value)}
            className="sm:col-span-2"
          />
        </div>
        <Button type="submit" variant="primary" busy={qualificationsMut.isPending}>
          Save qualifications
        </Button>
      </form>

      {confirming ? (
        <ConfirmDialog
          title={`Set ${name} to ${labelInline(status)}?`}
          confirmLabel={`Set to ${labelInline(status)}`}
          onCancel={() => setConfirming(false)}
          onConfirm={() => {
            setConfirming(false);
            gatesMut.mutate();
          }}
        >
          <p>
            Only active responders are eligible, so this responder gets no new alerts until the
            status is set back to active.
          </p>
        </ConfirmDialog>
      ) : null}
    </Dialog>
  );
}
