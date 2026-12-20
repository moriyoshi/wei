import { useQuery as baseUseQuery } from "@tanstack/solid-query";

/**
 * `useQuery` whose result never suspends.
 *
 * Reading `data` of a Solid Query result that has no data yet (the first load, or a new key without placeholder data)
 * suspends the nearest Suspense boundary. Ours exist for loading code (the viewer, the log viewer, the terminal), and above a
 * kept screen or terminal a suspend would take it out of the page for a moment: the canvas leaves the DOM, the keyboard focus
 * falls to the body and keys typed meanwhile are lost. So `data` is undefined while the query is pending, and is never
 * read from the resource then. Everything here already shows `isPending` and friends for loading states.
 */
export const useQuery: typeof baseUseQuery = ((options: unknown, queryClient?: unknown) => {
  const q = (baseUseQuery as (o: unknown, c?: unknown) => object)(options, queryClient) as {
    status: string;
    data: unknown;
  };
  return new Proxy(q, {
    get(target, prop) {
      if (prop === "data") return target.status === "pending" ? undefined : target.data;
      return Reflect.get(target, prop);
    },
  });
}) as typeof baseUseQuery;
