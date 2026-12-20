/**
 * The data of a query, or undefined while it has none, without ever suspending.
 *
 * Reading `data` of a Solid Query result that has no data yet (the first load, or a new key without placeholder data)
 * suspends the nearest Suspense boundary. The viewer's page is inside one (it loads the viewer's code), so a read in the
 * window list or the app launcher hid the whole screen for a moment: the canvas left the page, the keyboard focus fell to
 * the body and the keys typed meanwhile went nowhere. `isSuccess` is read first; it never suspends, and `data` is only
 * read when there is some.
 */
export function quietData<T>(q: { readonly isSuccess: boolean; readonly data: T | undefined }): T | undefined {
  return q.isSuccess ? q.data : undefined;
}
