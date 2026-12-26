import type { LucideIcon } from "lucide-react";
import type { ComponentPropsWithRef, MouseEvent } from "react";

const VARIANTS = {
  primary: "border-transparent bg-primary text-on-primary hover:bg-primary-hover",
  secondary: "border-control bg-panel text-ink hover:bg-lime-tint",
  danger: "border-t-red bg-red-tint text-t-red hover:bg-t-red hover:text-panel",
  quiet: "border-transparent bg-transparent text-muted hover:bg-canvas hover:text-ink",
} as const;

export type ButtonVariant = keyof typeof VARIANTS;

/**
 * Every variant keeps a border, transparent where it is not drawn, because a forced
 * colours mode replaces backgrounds and leaves the border as the only edge.
 */
export function buttonClass(variant: ButtonVariant, className = ""): string {
  return `inline-flex min-h-11 max-w-full cursor-pointer items-center justify-center gap-2 rounded-lg border px-3 py-2 text-base font-semibold transition-colors disabled:cursor-not-allowed disabled:opacity-50 aria-disabled:cursor-progress aria-disabled:opacity-70 ${VARIANTS[variant]} ${className}`;
}

export interface ButtonProps extends ComponentPropsWithRef<"button"> {
  variant?: ButtonVariant;
  icon?: LucideIcon;
  /** In progress: ignores presses but keeps keyboard focus, which `disabled` drops. */
  busy?: boolean;
}

export function Button({
  variant = "secondary",
  icon: Icon,
  busy = false,
  className,
  children,
  onClick,
  type = "button",
  ...rest
}: ButtonProps) {
  const handleClick = (e: MouseEvent<HTMLButtonElement>) => {
    if (busy) {
      e.preventDefault();
      return;
    }
    onClick?.(e);
  };
  return (
    <button
      type={type}
      aria-disabled={busy || undefined}
      onClick={handleClick}
      className={buttonClass(variant, className)}
      {...rest}
    >
      {Icon ? <Icon className="h-4 w-4 shrink-0" aria-hidden="true" /> : null}
      {children}
    </button>
  );
}

export interface IconButtonProps extends Omit<ButtonProps, "children" | "icon"> {
  icon: LucideIcon;
  label: string;
}

export function IconButton({ icon: Icon, label, variant = "quiet", ...rest }: IconButtonProps) {
  return (
    <Button variant={variant} aria-label={label} title={label} className="min-w-11" {...rest}>
      <Icon className="h-5 w-5" aria-hidden="true" />
    </Button>
  );
}

/** A record's reference that opens it. Reads as text, acts as a button. */
export function LinkButton({ className = "", ...rest }: ComponentPropsWithRef<"button">) {
  return (
    <button
      type="button"
      className={`link-button inline-flex cursor-pointer items-center gap-1.5 text-left font-bold text-ink underline decoration-control underline-offset-4 hover:decoration-2 ${className}`}
      {...rest}
    />
  );
}
