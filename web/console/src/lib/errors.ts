import { Code, ConnectError } from "@connectrpc/connect";
import { onlineManager } from "@tanstack/react-query";

/** The console refused the action before anything left this device. */
class NotSentError extends Error {}

/**
 * Called before every action. A press while offline must not wait: it would go out later,
 * when the coordinator has long since moved on.
 */
export function refuseOffline(): void {
  if (!onlineManager.isOnline()) throw new NotSentError();
}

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
  if (err instanceof NotSentError) {
    return {
      message: `${action} was not sent, because this device is offline. Try again when the connection is back.`,
      stepUp: false,
    };
  }
  if (!(err instanceof ConnectError)) {
    const detail = err instanceof Error ? sentence(err.message) : "";
    return { message: detail ? `${failed} ${detail}` : failed, stepUp: false };
  }
  // The words of the client library and of the server's, unless the server gave a cause.
  const late =
    err.code === Code.DeadlineExceeded && /timed out|deadline exceeded/i.test(err.rawMessage);
  const detail = late ? "The server did not answer in time." : sentence(err.rawMessage);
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
