import {
  Activity,
  Ambulance,
  BarChart3,
  ClipboardCheck,
  Clock,
  Gauge,
  LogOut,
  type LucideIcon,
  Monitor,
  Moon,
  RefreshCw,
  ShieldCheck,
  Sun,
  Users,
  Volume2,
  VolumeX,
} from "lucide-react";
import { type ReactNode, useEffect, useRef, useState } from "react";
import type { BoardSnapshot, EscalationItem } from "../gen/sauti/v1/console_pb";
import { type AuthSession, ROLE_LABELS } from "../lib/auth";
import { playChime } from "../lib/chime";
import { elapsedSince, type Moment } from "../lib/clock";
import { formatEAT, formatEATClock } from "../lib/format";
import { labelInline } from "../lib/labels";
import type { SessionWarning } from "../lib/session";
import { STREAM_LABELS, type StreamStatus } from "../lib/stream";
import { type ConsoleTab, TAB_LABELS, tabHref, tabsForRole } from "../lib/tabs";
import { THEME_CHOICES, type ThemeChoice, useTheme } from "../lib/theme";
import { useNow } from "../lib/useNow";
import { Button, buttonClass, IconButton } from "../ui/Button";
import { DialogAlerts } from "../ui/Dialog";

const STALE_AFTER_SEC = 30;

interface ShellProps {
  session: AuthSession;
  snapshot: BoardSnapshot | null;
  streamStatus: StreamStatus;
  /** When this device last got a board. */
  receivedAt: Moment | null;
  onRefresh: () => void;
  activeTab: ConsoleTab;
  onLogout: () => void;
  sessionWarning: SessionWarning | null;
  onExtendSession: () => Promise<void>;
  children: ReactNode;
}

const STREAM_DOTS: Record<StreamStatus, string> = {
  live: "bg-t-green",
  connecting: "bg-t-pending",
  reconnecting: "bg-t-yellow",
  error: "bg-t-red",
};

const TAB_ICONS: Record<ConsoleTab, LucideIcon> = {
  board: Activity,
  tasks: ClipboardCheck,
  ems: Ambulance,
  responders: Users,
  audit: ShieldCheck,
  ops: Gauge,
  reports: BarChart3,
};

const THEME_ICONS: Record<ThemeChoice, LucideIcon> = { system: Monitor, light: Sun, dark: Moon };

function tabBadges(
  snapshot: BoardSnapshot | null,
): Partial<Record<ConsoleTab, { count: number; urgent: boolean }>> {
  const c = snapshot?.taskCounts;
  return {
    board: {
      count: snapshot?.totalActiveCount || snapshot?.incidents.length || 0,
      urgent: false,
    },
    tasks: {
      count:
        (c?.unackedEscalations ?? 0) +
        (c?.locationCallbacks ?? 0) +
        (c?.followUpsPending ?? 0) +
        (c?.dsrsOpen ?? 0) +
        (c?.breachesOpen ?? 0),
      urgent:
        (c?.unackedEscalations ?? 0) > 0 ||
        (c?.locationCallbacks ?? 0) > 0 ||
        (c?.dsrsOverdue ?? 0) > 0 ||
        (c?.breachesOpen ?? 0) > 0,
    },
    ems: {
      count: (c?.deskUnanswered ?? 0) + (c?.deskWaiting ?? 0),
      urgent: (c?.deskUnanswered ?? 0) > 0,
    },
  };
}

function ThemeButton() {
  const [choice, choose] = useTheme();
  const next =
    THEME_CHOICES[(THEME_CHOICES.indexOf(choice) + 1) % THEME_CHOICES.length] ?? "system";
  return (
    <IconButton
      variant="secondary"
      icon={THEME_ICONS[choice]}
      label={`Theme: ${choice}. Switch to ${next}`}
      onClick={() => choose(next)}
    />
  );
}

/**
 * The words that a screen reader announces stay fixed. The age sits outside the live
 * region, or every tick would interrupt with the whole alert again.
 */
function StaleBar({
  receivedAt,
  streamStatus,
  onRefresh,
}: Pick<ShellProps, "receivedAt" | "streamStatus" | "onRefresh">) {
  const age = useNow(5_000, () => (receivedAt ? elapsedSince(receivedAt) : 0)) / 1_000;
  const stale = streamStatus === "error" || age >= STALE_AFTER_SEC;
  return (
    <>
      <div role="alert" className="sr-only">
        {stale
          ? "Live stream unavailable. Board data may be stale. Dispatch runs separately, and this console cannot confirm that it is working."
          : ""}
      </div>
      {stale ? (
        <div className="console-gutter flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-b border-t-red bg-red-tint py-2 font-semibold text-t-red">
          <p className="tabular-nums">
            Live stream unavailable: board data may be stale
            {receivedAt ? ` (last synced ${age}s ago)` : ""}. Dispatch runs separately, and this
            console cannot confirm that it is working.
          </p>
          <Button variant="danger" icon={RefreshCw} onClick={onRefresh}>
            Reconnect now
          </Button>
        </div>
      ) : null}
    </>
  );
}

function sessionWarningText({ endsAt, extendable, cutOffAt }: SessionWarning): string {
  const end = formatEATClock(endsAt);
  if (!extendable) {
    return `Your session ends at ${end}. Finish what you are doing, then sign in again.`;
  }
  if (cutOffAt) {
    return `Your idle time runs out at ${end}, but the console cannot reach the server to check. If it still cannot by ${formatEATClock(cutOffAt)}, it signs you out.`;
  }
  return `You will be signed out at ${end} because the console has been idle. Watching the board does not count as activity.`;
}

function SessionBar({
  warning,
  onExtend,
}: {
  warning: SessionWarning;
  onExtend: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  const extend = async () => {
    setBusy(true);
    setFailed(false);
    try {
      await onExtend();
    } catch {
      setFailed(true);
    } finally {
      setBusy(false);
    }
  };
  return (
    <div
      role="alert"
      className="console-gutter flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-b border-t-yellow bg-amber-tint py-2 font-semibold text-t-yellow"
    >
      <p className="flex items-start gap-2">
        <Clock className="mt-0.5 h-5 w-5 shrink-0" aria-hidden="true" />
        <span>
          {sessionWarningText(warning)}
          {failed ? " The console could not reach the server. Try again." : ""}
        </span>
      </p>
      {warning.extendable ? (
        <Button variant="primary" busy={busy} onClick={() => void extend()}>
          Stay signed in
        </Button>
      ) : (
        <a href="/auth/login?step_up=1" className={buttonClass("primary")}>
          Sign in again
        </a>
      )}
    </div>
  );
}

const keyOf = (e: EscalationItem) => `${e.incidentId}:${e.seq}`;

function newEscalationText(items: readonly EscalationItem[]): string {
  const first = items[0];
  if (!first) return "";
  const detail = `incident ${first.reference}: ${first.reasons.map(labelInline).join(", ")}`;
  return items.length > 1
    ? `${items.length} new escalations. One is ${detail}.`
    : `New escalation on ${detail}.`;
}

/**
 * Announces and chimes for new escalations, whichever section is open. `waiting` holds
 * all that arrived while staff were watching and that nobody has acknowledged, newest first.
 */
function useEscalationAlerts(
  snapshot: BoardSnapshot | null,
  soundEnabled: boolean,
): { latest: readonly EscalationItem[]; waiting: readonly EscalationItem[] } {
  const [latest, setLatest] = useState<readonly EscalationItem[]>([]);
  const [arrivedKeys, setArrivedKeys] = useState<readonly string[]>([]);
  const seenRef = useRef<Set<string> | null>(null);

  useEffect(() => {
    if (!snapshot) return;
    const seen = seenRef.current;
    seenRef.current = new Set(snapshot.escalations.map(keyOf));
    if (seen === null) return;
    const arrived = snapshot.escalations.filter((e) => !seen.has(keyOf(e)));
    if (arrived.length === 0) return;
    setLatest(arrived);
    setArrivedKeys((keys) => [...arrived.map(keyOf), ...keys]);
    if (soundEnabled) playChime();
  }, [snapshot, soundEnabled]);

  const escalations = snapshot?.escalations ?? [];
  const waiting = arrivedKeys.flatMap((key) => escalations.filter((e) => keyOf(e) === key));
  return { latest, waiting };
}

export function Shell({
  session,
  snapshot,
  streamStatus,
  receivedAt,
  onRefresh,
  activeTab,
  onLogout,
  sessionWarning,
  onExtendSession,
  children,
}: ShellProps) {
  const [soundEnabled, setSoundEnabled] = useState(false);
  const { latest, waiting } = useEscalationAlerts(snapshot, soundEnabled);
  const mainRef = useRef<HTMLElement | null>(null);
  const activeLinkRef = useRef<HTMLAnchorElement | null>(null);
  const shownTabRef = useRef(activeTab);

  const unacked = snapshot?.escalations.length ?? 0;
  const unanswered = snapshot?.taskCounts?.deskUnanswered ?? 0;
  const unansweredText = unanswered === 1 ? "1 incident" : `${unanswered} incidents`;
  const title = TAB_LABELS[activeTab];
  useEffect(() => {
    document.title = `${unacked > 0 ? `(${unacked}) ` : ""}${title} · Sauti Dispatch`;
  }, [unacked, title]);

  useEffect(() => {
    activeLinkRef.current?.scrollIntoView?.({ block: "nearest", inline: "center" });
    if (shownTabRef.current === activeTab) return;
    shownTabRef.current = activeTab;
    window.scrollTo?.(0, 0);
    mainRef.current?.focus({ preventScroll: true });
  }, [activeTab]);

  const suspended = Boolean(snapshot?.control?.suspended);
  const urgentBar =
    "console-gutter border-b border-t-red bg-red-tint py-2 font-semibold text-t-red";
  const sessionBar = sessionWarning ? (
    <SessionBar warning={sessionWarning} onExtend={onExtendSession} />
  ) : null;
  const standingAlerts = (
    <>
      <StaleBar receivedAt={receivedAt} streamStatus={streamStatus} onRefresh={onRefresh} />
      {suspended ? (
        <div role="alert" className={urgentBar}>
          Dispatch is suspended: {snapshot?.control?.reason || "Manual coordinator stop active."}
        </div>
      ) : null}
      {sessionBar}
    </>
  );
  const deskStatus = (
    <p role="status" className="sr-only">
      {unanswered > 0 ? `912 did not confirm ${unansweredText}.` : ""}
    </p>
  );
  const allAlerts = (
    <div className="no-print">
      {deskStatus}
      <div aria-live="assertive" aria-atomic="true">
        {waiting[0] ? (
          <p key={keyOf(waiting[0])} className={urgentBar}>
            {newEscalationText(waiting)}
          </p>
        ) : null}
      </div>
      {standingAlerts}
    </div>
  );

  const badges = tabBadges(snapshot);
  const surge = Boolean(snapshot?.surge?.surge);
  const role = session.role ? ROLE_LABELS[session.role] : "Unknown role";

  return (
    <div className="min-h-dvh min-w-0 bg-canvas text-ink">
      {/* biome-ignore lint/a11y/useValidAnchor: a skip link navigates within the page */}
      <a
        href="#main"
        className="skip-link"
        onClick={(e) => {
          // The address holds the section, so the jump must not replace it.
          e.preventDefault();
          mainRef.current?.focus();
        }}
      >
        Skip to workspace
      </a>

      <div aria-live="assertive" aria-atomic="true" className="sr-only">
        {/* A new key replaces the node, so the same words are announced again. */}
        {latest[0] ? <p key={keyOf(latest[0])}>{newEscalationText(latest)}</p> : null}
      </div>

      {deskStatus}

      <div className="alert-bar no-print">{standingAlerts}</div>

      {!suspended && surge ? (
        <div
          role="status"
          className="console-gutter border-b border-t-yellow/50 bg-amber-tint py-2 font-semibold text-t-yellow"
        >
          Surge active: {snapshot?.surge?.waiting ?? 0} waiting incidents,{" "}
          {snapshot?.surge?.available ?? 0} available responders. Queue ordered by severity then T2.
        </div>
      ) : null}

      <header className="no-print border-b border-line bg-panel">
        <div className="console-gutter mx-auto flex max-w-[1440px] flex-wrap items-center justify-between gap-x-3 gap-y-2 py-2">
          <div className="flex min-w-0 items-center gap-3">
            <span
              className="hidden h-11 w-11 shrink-0 items-center justify-center rounded-lg border border-line bg-brand font-bold text-lime sm:inline-flex"
              aria-hidden="true"
            >
              SD
            </span>
            <div className="min-w-0">
              <p className="truncate text-lg font-bold text-ink">
                Sauti Dispatch
                <span className="ml-2 hidden text-base font-semibold text-muted lg:inline">
                  Coordinator Console
                </span>
              </p>
              <p className="flex flex-wrap items-center gap-x-1.5 text-muted tabular-nums">
                <span
                  className={`h-2.5 w-2.5 shrink-0 rounded-full ${STREAM_DOTS[streamStatus]}`}
                  aria-hidden="true"
                />
                <span className="whitespace-nowrap">{STREAM_LABELS[streamStatus]}</span>
                <span>
                  <span aria-hidden="true" className="hidden sm:inline">
                    ·{" "}
                  </span>
                  {formatEAT(snapshot?.generatedAt)}
                </span>
              </p>
            </div>
          </div>

          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <div className="min-w-0 max-w-56 flex-1 basis-32 md:flex-none md:text-right">
              <p className="truncate font-semibold text-ink">{session.display_name || "Staff"}</p>
              <p className="truncate text-muted">{role}</p>
            </div>
            <Button
              title={soundEnabled ? "Mute the escalation chime" : "Chime on every new escalation"}
              // Turning it on sounds it once, so staff know this device can be heard.
              onClick={() => setSoundEnabled(soundEnabled ? false : playChime())}
              className={`min-w-11 ${soundEnabled ? "bg-lime-tint" : ""}`}
              icon={soundEnabled ? Volume2 : VolumeX}
            >
              <span className="sr-only sm:not-sr-only">
                {soundEnabled ? "Chime on" : "Chime off"}
              </span>
            </Button>
            <ThemeButton />
            <Button icon={LogOut} onClick={onLogout} className="min-w-11">
              <span className="sr-only sm:not-sr-only">Sign out</span>
            </Button>
          </div>
        </div>

        <nav aria-label="Console sections" className="console-gutter mx-auto max-w-[1440px]">
          <div className="nav-strip">
            {tabsForRole(session.role).map((tab) => {
              const Icon = TAB_ICONS[tab];
              const active = activeTab === tab;
              const badge = badges[tab];
              return (
                <a
                  key={tab}
                  ref={active ? activeLinkRef : undefined}
                  href={tabHref(tab)}
                  aria-current={active ? "page" : undefined}
                  // A browser leaves a half-visible link where it is; bring all of it in.
                  onFocus={(e) =>
                    e.currentTarget.scrollIntoView?.({ block: "nearest", inline: "nearest" })
                  }
                  className={`inline-flex min-h-11 shrink-0 items-center gap-2 border-b-[3px] px-3 py-2 font-semibold -outline-offset-2 transition-colors ${
                    active
                      ? "border-primary text-ink"
                      : "border-transparent text-muted hover:border-line-strong hover:text-ink"
                  }`}
                >
                  <Icon className="h-4 w-4 shrink-0" aria-hidden="true" />
                  {TAB_LABELS[tab]}
                  {badge && badge.count > 0 ? (
                    <span
                      className={`rounded-full px-2 text-sm font-bold tabular-nums ${
                        badge.urgent ? "bg-red-tint text-t-red" : "bg-lime text-brand"
                      }`}
                    >
                      {badge.count}
                    </span>
                  ) : null}
                </a>
              );
            })}
          </div>
        </nav>
      </header>

      <main
        id="main"
        ref={mainRef}
        tabIndex={-1}
        className="console-gutter console-main mx-auto max-w-[1440px]"
      >
        <h1 className="sr-only">{title}</h1>
        <DialogAlerts value={{ all: allAlerts, session: sessionBar }}>{children}</DialogAlerts>
      </main>
    </div>
  );
}
