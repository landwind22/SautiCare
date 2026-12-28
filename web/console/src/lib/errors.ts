import { Code, ConnectError } from "@connectrpc/connect";

export interface ActionError {
  message: string;
  /** The server wants a recent sign-in (RFC 9470), not a different request. */
  stepUp: boolean;
  /** The server did not say whether the action took effect. */
  unconfirmed?: boolean;
}

const UNCONFIRMED =
  "It may or may not have been recorded. Refresh and check the record before you try again.";

function sentence(text: string): string {
  const t = text.trim();
  if (!t) return "";
  const capital = t.charAt(0).toUpperCase() + t.slice(1);
  return /[.!?]$/.test(capital) ? capital : `${capital}.`;
}

/**
 * Turns a failed action into what happened and what to do next. `action` names the
 * attempt, for example "Close incident". `unconfirmed` replaces the advice given when
 * the server does not say whether the action took effect.
 */
export function describeActionError(
  err: unknown,
  action: string,
  unconfirmed = UNCONFIRMED,
): ActionError {
  const failed = `${action} failed.`;
  if (!(err instanceof ConnectError)) {
    const detail = err instanceof Error ? sentence(err.message) : "";
    return { message: detail ? `${failed} ${detail}` : failed, stepUp: false };
  }
  const detail = sentence(err.rawMessage);
  switch (err.code) {
    case Code.FailedPrecondition:
      // The same code reports an illegal state change, where signing in again
      // would not help, so the step-up text has to be matched.
      return /authentication/i.test(err.rawMessage)
        ? {
            message: `${action} needs a recent sign-in. Confirm your identity to continue.`,
            stepUp: true,
          }
        : {
            message: `${failed} The record is not in a state that allows it. ${detail}`,
            stepUp: false,
          };
    case Code.Aborted:
      return {
        message: `${failed} The record changed while you were working. Refresh, review it, then try again. ${detail}`,
        stepUp: false,
      };
    case Code.Unauthenticated:
      return { message: `${failed} Your session has ended. Sign in again.`, stepUp: false };
    case Code.PermissionDenied:
      return { message: `${failed} Your role does not allow it.`, stepUp: false };
    case Code.ResourceExhausted:
      return {
        message: `${failed} Too many requests. Wait a minute, then try again.`,
        stepUp: false,
      };
    case Code.InvalidArgument:
    case Code.NotFound:
      return { message: `${failed} ${detail}`, stepUp: false };
    default:
      return {
        unconfirmed: true,
        message: [`${action} was not confirmed.`, detail, unconfirmed].filter(Boolean).join(" "),
        stepUp: false,
      };
  }
}
