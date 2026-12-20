import { api } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import { started } from "./actions";
import { pluginImagesOf } from "../lib/catalog";
import type { CatalogBoxCreate, CatalogEntry, CatalogProblem, Operation } from "./types";

/**
 * The catalog of ready-made boxes (`GET /box-catalog`): each entry with its versions, what its build may reach, what it asks for, and for
 * every version and type whether the box is built here. It is worked out offline, so it is cheap to ask again; a `boxes` event does (state.ts).
 */
export function useBoxCatalog() {
  return useQuery(() => ({
    queryKey: keys.boxCatalog,
    queryFn: ({ signal }) => api<CatalogEntry[]>("GET", "/box-catalog", { signal }),
    staleTime: Infinity,
    enabled: session.auth().signedIn,
  }));
}

/**
 * The entries of the catalog that are the image of a plugin (`plugin_image`): the daemon builds and uses them for the plugin's container, and
 * a machine is never launched from them. By entry name; empty while the catalog loads.
 */
export function usePluginImages() {
  const q = useBoxCatalog();
  return () => pluginImagesOf(q.data);
}

/**
 * The entries of the administrator's catalog directory that the daemon left out, each with its file and field. The directory is read when the
 * daemon starts, so this does not change while it runs. A daemon without the route answers 404: the page then has nothing to say.
 */
export function useCatalogProblems() {
  return useQuery(() => ({
    queryKey: keys.boxCatalogProblems,
    queryFn: ({ signal }) => api<CatalogProblem[]>("GET", "/box-catalog/problems", { signal }),
    staleTime: Infinity,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

/** Builds a box of the catalog (`POST /boxes/:create` with a `catalog` source): an operation with stages that Cancel stops. */
export const buildCatalogBox = (body: CatalogBoxCreate) =>
  api<Operation>("POST", "/boxes/:create", { body }).then(started);
