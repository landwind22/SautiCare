import { useCallback, useSyncExternalStore } from "react";
import { type ConsoleRole, canViewStudyReports } from "./auth";

export const CONSOLE_TABS = [
  "board",
  "tasks",
  "ems",
  "responders",
  "audit",
  "ops",
  "reports",
] as const;
export type ConsoleTab = (typeof CONSOLE_TABS)[number];

export const TAB_LABELS: Record<ConsoleTab, string> = {
  board: "Live Board",
  tasks: "Tasks & Tool 4",
  ems: "912",
  responders: "Responders",
  audit: "Audit & Control",
  ops: "Reliability",
  reports: "MoH & Financing",
};

export function tabHref(tab: ConsoleTab): string {
  return `#/${tab}`;
}

export function tabsForRole(role: ConsoleRole | undefined): ConsoleTab[] {
  return CONSOLE_TABS.filter((tab) => tab !== "reports" || canViewStudyReports(role));
}

function subscribe(onChange: () => void): () => void {
  window.addEventListener("hashchange", onChange);
  return () => window.removeEventListener("hashchange", onChange);
}

/** The section in the address bar, so reload, Back and bookmarks keep the place. */
export function useTab(role: ConsoleRole | undefined): ConsoleTab {
  const getTab = useCallback(
    () => tabsForRole(role).find((tab) => tabHref(tab) === window.location.hash) ?? "board",
    [role],
  );
  return useSyncExternalStore(subscribe, getTab);
}
