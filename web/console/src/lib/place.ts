import { createContext } from "react";
import { CONSOLE_TABS, type ConsoleTab, tabHref } from "./tabs";

const STORAGE_KEY = "sauti-console-place";
/** The server gives a sign-in 5 minutes. After a longer absence the board comes first. */
const KEEP_MS = 10 * 60_000;

/** Where a coordinator was. No reason, name or number may ever be added to this. */
export interface Place {
  tab: ConsoleTab;
  incidentId: string | null;
}

/** The incident that is open around a component, if one is. */
export const OpenIncident = createContext<string | null>(null);

/** Before a sign-in leaves the page. The browser drops this when the tab closes. */
export function keepPlace(incidentId: string | null): void {
  const tab = CONSOLE_TABS.find((t) => tabHref(t) === window.location.hash) ?? "board";
  const place: Place = { tab, incidentId };
  try {
    window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify({ ...place, at: Date.now() }));
  } catch {
    // Storage can be blocked by policy. The sign-in then comes back to the board.
  }
}

/** The place that was kept, once. */
export function takePlace(): Place | null {
  try {
    const stored = JSON.parse(window.sessionStorage.getItem(STORAGE_KEY) ?? "null");
    window.sessionStorage.removeItem(STORAGE_KEY);
    const tab = CONSOLE_TABS.find((t) => t === stored?.tab);
    const age = Date.now() - Number(stored?.at);
    if (!tab || !(age >= 0 && age < KEEP_MS)) return null;
    return { tab, incidentId: typeof stored.incidentId === "string" ? stored.incidentId : null };
  } catch {
    return null;
  }
}
