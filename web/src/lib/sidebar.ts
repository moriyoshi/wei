import { createSignal } from "solid-js";

/** Whether the person has put the sidebar away on a wide screen. Kept in this browser; a narrow screen has its drawer either way. */
const KEY = "wei.sidebar";

function read(): boolean {
  try {
    return localStorage.getItem(KEY) === "hidden";
  } catch {
    return false; // storage can be unavailable: the sidebar stays
  }
}

const [hidden, setHidden] = createSignal(read());
export { hidden as sidebarHidden };

/** Puts the choice on the page itself, so the style that hides the sidebar is there from the first paint. */
export function applySidebar() {
  if (hidden()) document.documentElement.setAttribute("data-sidebar", "hidden");
  else document.documentElement.removeAttribute("data-sidebar");
}

export function setSidebarHidden(h: boolean) {
  setHidden(h);
  try {
    if (h) localStorage.setItem(KEY, "hidden");
    else localStorage.removeItem(KEY);
  } catch {
    // Not fatal: the choice still applies to this page.
  }
  applySidebar();
}
