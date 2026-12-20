import { api } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import type { ChangeList } from "./types";

export interface ChangeFilters {
  environment?: string;
  /** One kind (the API takes several; the page asks for one at a time). */
  kind?: string;
  /** A class of actor: person, vagrantfile, machine or daemon. */
  by?: string;
  /** How many entries, newest first (the page grows it with "Show older"). */
  limit?: number;
}

/**
 * The change log (GET /changes): one list of what changed, newest first. The state stream's `changes` event says when it has a new
 * entry (`applyStateEvent` asks every list again).
 */
export function useChanges(f: () => ChangeFilters) {
  return useQuery(() => ({
    queryKey: keys.changes(f()),
    queryFn: ({ signal }) =>
      api<ChangeList>("GET", "/changes", {
        signal,
        query: {
          environment: f().environment,
          kind: f().kind,
          by: f().by,
          limit: f().limit ?? 50,
        },
      }),
    staleTime: 10_000,
    enabled: session.auth().signedIn,
  }));
}
