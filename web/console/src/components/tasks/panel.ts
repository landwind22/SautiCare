import type { UseQueryResult } from "@tanstack/react-query";
import type { ListTasksResponse } from "../../gen/sauti/v1/console_pb";
import type { ConsoleRole } from "../../lib/auth";
import type { OutcomeControls } from "../../ui/Notice";

export interface TaskPanelProps {
  role: ConsoleRole | undefined;
  query: UseQueryResult<ListTasksResponse>;
  /** Results from every panel share one message, docked in view. */
  outcome: OutcomeControls;
  onChanged: () => void;
}

/** The count beside a panel's title. Unknown until the list has loaded, never zero. */
export function countLabel(count: number | undefined, noun: string): string {
  return count === undefined ? "" : `${count} ${noun}`;
}
