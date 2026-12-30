import { Code, ConnectError } from "@connectrpc/connect";
import { useQuery } from "@tanstack/react-query";
import { FolderOpen, RefreshCw } from "lucide-react";
import { consoleClient } from "../lib/client";
import { Button } from "../ui/Button";

/** The digits of a text that is digits, spaces and dashes only, or "". */
export function digitsOf(text: string): string {
  return /^[\d\s-]+$/.test(text) ? text.replace(/[\s-]/g, "") : "";
}

/** A whole reference, however the person who read it out grouped it, or "". */
export function typedReference(search: string): string {
  const digits = digitsOf(search);
  return digits.length === 10 ? digits : "";
}

/**
 * Looks a reference up among all cases, for the ones that the queue does not hold: it has
 * the open cases only, and a long queue is cut short. Stays mounted, so that a screen
 * reader hears the answer.
 */
export function FindCase({
  reference,
  onOpen,
}: {
  reference: string;
  onOpen: (id: string) => void;
}) {
  const query = useQuery({
    queryKey: ["find-incident", reference],
    queryFn: async () => (await consoleClient.findIncident({ reference })).incidentId,
    enabled: reference !== "",
    staleTime: 0,
    retry: (failures, err) => ConnectError.from(err).code !== Code.InvalidArgument && failures < 1,
  });
  const mistyped = query.isError && ConnectError.from(query.error).code === Code.InvalidArgument;

  let answer = "";
  if (reference === "") answer = "";
  else if (mistyped) answer = `${reference} has a wrong digit. Ask for the reference again.`;
  else if (query.isError) answer = "Unable to search all cases.";
  else if (query.isPending) answer = `Looking for ${reference} among all cases…`;
  else if (query.data) answer = `Case ${reference} is not in the list below, but it is on record.`;
  else answer = `No case has the reference ${reference}, open or closed.`;

  return (
    <div className={answer ? "flex flex-wrap items-center gap-x-4 gap-y-2 pb-3" : "sr-only"}>
      <p role="status" className="font-semibold text-ink tabular-nums">
        {answer}
      </p>
      {reference && query.data ? (
        <Button icon={FolderOpen} onClick={() => onOpen(query.data)}>
          Open case
        </Button>
      ) : null}
      {reference && query.isError && !mistyped ? (
        <Button icon={RefreshCw} busy={query.isFetching} onClick={() => void query.refetch()}>
          Retry
        </Button>
      ) : null}
    </div>
  );
}
