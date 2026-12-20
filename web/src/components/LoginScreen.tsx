import { Show } from "solid-js";
import type { SignedOutReason } from "../api/session";
import { LOGIN_COMMAND } from "../lib/cli";
import { CopyButton } from "./CopyButton";
import { Logo } from "./Logo";

const HEADLINE: Record<SignedOutReason, string> = {
  none: "Sign in to continue",
  expired: "Your session ended",
  "bad-link": "That login link didn't work",
  "logged-out": "You're logged out",
  unreachable: "Can't reach the daemon",
  "host-not-allowed": "The daemon doesn't accept this address",
  "origin-not-allowed": "The daemon refused this page's origin",
  "wrong-origin": "That login was made for another address",
  "proxy-refused": "A proxy or tunnel in front of the daemon refused the request",
  "proxy-signin": "The proxy in front of the daemon wants you to sign in again",
};

const DETAIL: Record<SignedOutReason, string> = {
  none: "This page needs a login link from the daemon.",
  expired: "Sessions last 12 hours, or until the daemon restarts. You'll return to the page you were on.",
  "bad-link":
    "A login link works once, and expires after a minute (ten for a public address). Opening it twice, a reload or a second tab spends it. Get a new one.",
  "logged-out": "Get a new login link when you want to come back.",
  unreachable: "Check that weid is running, then get a new login link.",
  "host-not-allowed":
    "The address in the browser's address bar is not one the daemon was told to answer at, so it refused the request (a guard against other web sites using it).",
  "origin-not-allowed":
    "This page's origin is not the address the request reached. A proxy or tunnel in front of the daemon may be changing it, or the address isn't allowed yet.",
  "wrong-origin":
    "A login link, and the session it makes, work only at the address they were made for. This page is at another one.",
  "proxy-signin":
    "The sign-in you made to the proxy (a tunnel, Google IAP, Cloudflare Access, oauth2-proxy and the like) has ended. Reload this page to sign in to it again; your session with the daemon is kept.",
  "proxy-refused":
    "The page loaded, but a call to the daemon was answered by something in front of it, not by the daemon. A private tunnel (a VS Code or Microsoft dev tunnel) does this when this browser is not signed in to it: open the tunnel's address in this browser, sign in with the account that owns it, or check who may use the port.",
};

/** What to do, beyond getting a new link, for the reasons the daemon's request rules cause. */
function Advice(p: { reason: SignedOutReason }) {
  const origin = location.origin;
  const allow = `sudo weid ui --public-url ${origin}`;
  return (
    <Show when={p.reason === "host-not-allowed" || p.reason === "origin-not-allowed"}>
      <p class="m-0">
        If you reach the daemon through a tunnel, a proxy or another address, allow this one on the host, then get a new
        link:
      </p>
      <pre class="cmd">{allow}</pre>
      <div class="row">
        <CopyButton text={() => allow} label="Copy command" />
      </div>
    </Show>
  );
}

const RULES: SignedOutReason[] = [
  "host-not-allowed",
  "origin-not-allowed",
  "wrong-origin",
  "bad-link",
  "unreachable",
  "proxy-refused",
  "proxy-signin",
];

export function LoginScreen(p: { reason: SignedOutReason; detail?: string }) {
  return (
    <div class="login-wrap">
      <main class="card login-card" id="main">
        <div class="brand p-0">
          <Logo class="brand-mark" />
        </div>
        <h1 class="page-title">{HEADLINE[p.reason]}</h1>
        <p class="m-0">{DETAIL[p.reason]}</p>
        <Show when={RULES.includes(p.reason)}>
          <dl class="m-0" data-testid="login-diagnostics">
            <dt>This page is at</dt>
            <dd>
              <code>{location.origin}</code>
            </dd>
            <Show when={p.detail}>
              <dt>The server said</dt>
              <dd>{p.detail}</dd>
            </Show>
          </dl>
          <Advice reason={p.reason} />
          <Show when={p.reason === "wrong-origin"}>
            <p class="m-0">
              Get a link for this address:{" "}
              <code>
                {LOGIN_COMMAND} --url {location.origin}
              </code>
            </p>
          </Show>
        </Show>
        <p class="m-0">
          In a terminal on the host, run this. It opens the page in the host's browser when one is configured, and
          otherwise prints a link to open in this browser:
        </p>
        <pre class="cmd">{LOGIN_COMMAND}</pre>
        <div class="row">
          <CopyButton text={() => LOGIN_COMMAND} label="Copy command" />
          <Show
            when={
              p.reason === "expired" ||
              p.reason === "unreachable" ||
              p.reason === "proxy-refused" ||
              p.reason === "proxy-signin"
            }
          >
            <button type="button" class="btn" onClick={() => location.reload()}>
              Try again
            </button>
          </Show>
        </div>
        <p class="hint m-0">
          The link carries a one-time token in the address after #. This page removes it from the address bar and
          history as soon as it loads, and keeps the session only in this tab.
        </p>
      </main>
    </div>
  );
}
