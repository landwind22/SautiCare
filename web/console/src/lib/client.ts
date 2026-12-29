import { createClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { MutationCache, QueryClient } from "@tanstack/react-query";
import { ConsoleService } from "../gen/sauti/v1/console_pb";
import { noteAnswer } from "./activity";
import { refuseOffline } from "./errors";

const baseUrl = typeof window === "undefined" ? "http://127.0.0.1:8081" : window.location.origin;

/**
 * How long a call may take. The server gives its slowest one, EnterCase, 15 s, so its own
 * answer comes before this. The live stream opts out.
 */
const ANSWER_WITHIN_MS = 20_000;

const transport = createConnectTransport({
  baseUrl,
  defaultTimeoutMs: ANSWER_WITHIN_MS,
  fetch: async (input, init) => {
    const response = await fetch(input, { ...init, credentials: "same-origin" });
    noteAnswer(String(input), init?.headers, response.ok);
    return response;
  },
});

export const consoleClient = createClient(ConsoleService, transport);

export const queryClient = new QueryClient({
  mutationCache: new MutationCache({ onMutate: refuseOffline }),
  defaultOptions: {
    // The default holds an action until the device is online. If one ever gets past the
    // check above, it must go out at once or fail, and not wait.
    mutations: { networkMode: "always" },
    queries: {
      staleTime: 10_000,
      retry: 1,
      refetchOnWindowFocus: false,
    },
  },
});
