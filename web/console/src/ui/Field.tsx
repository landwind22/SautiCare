import { type ComponentPropsWithRef, type ReactNode, useId, useRef, useState } from "react";
import { flushSync } from "react-dom";

const CONTROL =
  "w-full min-w-0 rounded-lg border border-control bg-field px-3 py-2 text-base text-ink disabled:cursor-not-allowed disabled:opacity-60 aria-invalid:border-2 aria-invalid:border-t-red";

interface FieldShellProps {
  label: string;
  hint?: ReactNode;
  error?: string | null | undefined;
  /** Keeps the name for assistive technology where the layout already shows it. */
  hideLabel?: boolean | undefined;
  className?: string | undefined;
}

function useFieldIds({ hint, error }: Pick<FieldShellProps, "hint" | "error">) {
  const id = useId();
  const labelId = `${id}-label`;
  const hintId = `${id}-hint`;
  const errorId = `${id}-error`;
  const describedBy = [hint ? hintId : "", error ? errorId : ""].filter(Boolean).join(" ");
  return { id, labelId, hintId, errorId, describedBy: describedBy || undefined };
}

function FieldShell({
  label,
  hint,
  error,
  hideLabel,
  className = "",
  ids,
  children,
}: FieldShellProps & { ids: ReturnType<typeof useFieldIds>; children: ReactNode }) {
  return (
    <div className={`flex min-w-0 flex-col gap-1 ${className}`}>
      <label htmlFor={ids.id} className={hideLabel ? "sr-only" : "font-semibold text-ink"}>
        {label}
      </label>
      {hint ? (
        <p id={ids.hintId} className="text-muted">
          {hint}
        </p>
      ) : null}
      {error ? (
        <p id={ids.errorId} className="font-semibold text-t-red">
          <span className="sr-only">Error: </span>
          {error}
        </p>
      ) : null}
      {children}
    </div>
  );
}

type TextFieldProps = FieldShellProps & Omit<ComponentPropsWithRef<"input">, "id" | "className">;

export function TextField({ label, hint, error, hideLabel, className, ...input }: TextFieldProps) {
  const ids = useFieldIds({ hint, error });
  return (
    <FieldShell {...{ label, hint, error, hideLabel, className, ids }}>
      <input
        id={ids.id}
        type="text"
        aria-invalid={error ? true : undefined}
        aria-describedby={ids.describedBy}
        className={CONTROL}
        {...input}
      />
    </FieldShell>
  );
}

/**
 * One field's error. `check` shows the problem and moves focus to the field, with the
 * message already in place so that a screen reader reads it as part of the field.
 */
export function useFieldError() {
  const ref = useRef<HTMLInputElement | null>(null);
  const [error, setError] = useState<string | null>(null);
  const check = (problem: string | null): boolean => {
    flushSync(() => setError(problem));
    if (problem) ref.current?.focus();
    return problem === null;
  };
  return { ref, error, check };
}

export interface Option<V extends string> {
  value: V;
  label: string;
}

type SelectFieldProps<V extends string> = FieldShellProps &
  Omit<ComponentPropsWithRef<"select">, "id" | "className" | "value" | "onChange"> & {
    value: V;
    options: readonly Option<V>[];
    onChange: (value: V) => void;
  };

export function SelectField<V extends string>({
  label,
  hint,
  error,
  hideLabel,
  className,
  options,
  value,
  onChange,
  ...select
}: SelectFieldProps<V>) {
  const ids = useFieldIds({ hint, error });
  return (
    <FieldShell {...{ label, hint, error, hideLabel, className, ids }}>
      <select
        id={ids.id}
        value={value}
        onChange={(e) => {
          const next = options.find((o) => o.value === e.target.value);
          if (next) onChange(next.value);
        }}
        aria-describedby={ids.describedBy}
        className={CONTROL}
        {...select}
      >
        {options.map((o) => (
          <option key={o.value} value={o.value}>
            {o.label}
          </option>
        ))}
      </select>
    </FieldShell>
  );
}

interface ChoiceFieldProps<V extends string> extends FieldShellProps {
  options: readonly Option<V>[];
  value: V | "";
  onChange: (value: V) => void;
  required?: boolean;
}

/** One answer from a few, all of them in sight and one press away. */
export function ChoiceField<V extends string>({
  label,
  hint,
  error,
  className = "",
  options,
  value,
  onChange,
  required,
}: ChoiceFieldProps<V>) {
  const ids = useFieldIds({ hint, error });
  return (
    <div
      role="radiogroup"
      aria-labelledby={ids.labelId}
      aria-describedby={ids.describedBy}
      aria-invalid={error ? true : undefined}
      aria-required={required}
      className={`min-w-0 ${className}`}
    >
      <p id={ids.labelId} className="font-semibold text-ink">
        {label}
      </p>
      {hint ? (
        <p id={ids.hintId} className="text-muted">
          {hint}
        </p>
      ) : null}
      {error ? (
        <p id={ids.errorId} className="font-semibold text-t-red">
          <span className="sr-only">Error: </span>
          {error}
        </p>
      ) : null}
      <div className="mt-1 flex flex-wrap gap-2">
        {options.map((o) => (
          <label
            key={o.value}
            className={`inline-flex cursor-pointer items-center gap-2 rounded-lg border px-3 py-2 text-ink transition-colors hover:bg-canvas has-checked:border-primary has-checked:bg-lime-tint has-disabled:cursor-not-allowed has-disabled:opacity-60 ${
              error ? "border-t-red" : "border-control"
            }`}
          >
            <input
              type="radio"
              name={ids.id}
              value={o.value}
              checked={value === o.value}
              onChange={() => onChange(o.value)}
            />
            {o.label}
          </label>
        ))}
      </div>
    </div>
  );
}

export function CheckboxField({
  label,
  ...input
}: { label: string } & Omit<ComponentPropsWithRef<"input">, "type" | "className">) {
  return (
    <label className="inline-flex cursor-pointer items-center gap-2 font-medium text-ink">
      <input type="checkbox" {...input} />
      {label}
    </label>
  );
}

/** One choice from a few, shown as pressed buttons. */
export function ToggleGroup<V extends string>({
  label,
  options,
  value,
  onChange,
}: {
  label: string;
  options: readonly Option<V>[];
  value: V;
  onChange: (value: V) => void;
}) {
  return (
    <fieldset className="flex min-w-0 flex-wrap items-center gap-1.5 border-0 p-0">
      <legend className="sr-only">{label}</legend>
      {options.map((o) => (
        <button
          key={o.value}
          type="button"
          aria-pressed={value === o.value}
          onClick={() => onChange(o.value)}
          className="cursor-pointer rounded-full border border-control bg-panel px-3 py-2 font-semibold text-ink transition-colors hover:bg-lime-tint aria-pressed:border-primary aria-pressed:bg-primary aria-pressed:text-on-primary"
        >
          {o.label}
        </button>
      ))}
    </fieldset>
  );
}

/** The inset area that groups a form's fields inside a panel. */
export function FormRow({ className = "", ...form }: ComponentPropsWithRef<"form">) {
  return (
    <form
      noValidate
      className={`grid grid-cols-1 items-end gap-3 rounded-lg border border-line bg-canvas p-3 sm:flex sm:flex-wrap ${className}`}
      {...form}
    />
  );
}
