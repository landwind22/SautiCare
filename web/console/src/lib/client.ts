import { createClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { QueryClient } from "@tanstack/react-query";
import { ConsoleService } from "../gen/sauti/v1/console_pb";
import { noteAnswer } from "./activity";

const baseUrl = typeof window === "undefined" ? "http://127.0.0.1:8081" : window.location.origin;

const transport = createConnectTransport({
  baseUrl,
  fetch: async (input, init) => {
    const response = await fetch(input, { ...init, credentials: "same-origin" });
    noteAnswer(String(input), init?.headers, response.ok);
    return response;
  },
});

export const consoleClient = createClient(ConsoleService, transport);

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 10_000,
      retry: 1,
      refetchOnWindowFocus: false,
    },
  },
});
