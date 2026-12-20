import "./lib/migrate-storage";
import { render } from "solid-js/web";
import { session } from "./api/session";
import { App } from "./app";
import { applySidebar } from "./lib/sidebar";
import { applyTheme } from "./lib/theme";
import "./styles.css";

applyTheme();
applySidebar();

// Swap a login fragment for a session before anything renders, so the token
// never reaches the router, the history or a request.
void session.consumeLoginFragment().finally(() => {
  render(() => <App />, document.getElementById("app")!);
});

// A new login link pasted into this tab only changes the fragment, so no reload happens.
window.addEventListener("hashchange", () => void session.consumeLoginFragment());
