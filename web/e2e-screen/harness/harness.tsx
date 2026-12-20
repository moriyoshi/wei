// A page that shows one screen and records what the component reports. It is
// only used by the browser tests (npm run e2e:screen).
import { render } from "solid-js/web";
import { createSignal } from "solid-js";
import { ScreenView } from "../../src/screen";
import type { ScreenFit, ScreenHandle, ScreenSession, ScreenState } from "../../src/screen";

const q = new URLSearchParams(location.hash.slice(1));
const session: ScreenSession = {
  url: q.get("url") ?? "",
  password: q.get("password") ?? "",
  kind: (q.get("kind") as any) ?? "console",
};
const [clipboard, setClipboard] = createSignal(q.get("clipboard") === "1");
const [fit, setFit] = createSignal<ScreenFit>((q.get("fit") as ScreenFit) ?? "scale");
const hooks = {
  states: [] as ScreenState[],
  notices: [] as string[],
  focus: [] as boolean[],
  progress: [] as any[],
  leaves: 0,
  atConnected: "",
  handle: undefined as ScreenHandle | undefined,
  setClipboard,
  setFit,
};
(window as any).__screen = hooks;

const stateEl = document.getElementById("state")!;
if (q.get("small") === "1") document.getElementById("stage")!.classList.add("small");
const show = () =>
  render(
    () => (
      <ScreenView
        session={session}
        clipboard={clipboard()}
        fit={fit()}
        onState={(s) => {
          hooks.states.push(s);
          // what a page that wants to type at once does: focus the moment it is connected
          if (s.state === "connected" && q.get("focusat") === "1") {
            hooks.handle?.focus();
            hooks.atConnected = document.activeElement?.tagName ?? "";
          }
          stateEl.textContent =
            s.state + ("reason" in s ? `: ${s.reason}` : "") + ("message" in s ? `: ${s.message} [${s.code}]` : "");
        }}
        onNotice={(m) => hooks.notices.push(m)}
        onNoticeGone={(m) => hooks.notices.splice(0, hooks.notices.length, ...hooks.notices.filter((n) => n !== m))}
        onFocusChange={(f) => hooks.focus.push(f)}
        onProgress={(p) => hooks.progress.push(p)}
        onLeave={q.get("leave") === "1" ? () => hooks.leaves++ : undefined}
        ref={(h) => {
          hooks.handle = h;
        }}
      />
    ),
    document.getElementById("stage")!,
  );
// With defer=1 the screen is only opened by a click, to show that nothing is loaded before.
if (q.get("defer") === "1") {
  const b = document.getElementById("open")!;
  b.hidden = false;
  b.onclick = () => {
    b.hidden = true;
    show();
  };
} else show();
document.getElementById("cad")!.onclick = () => hooks.handle?.ctrlAltDel();
document.getElementById("release")!.onclick = () => hooks.handle?.releaseKeys();
document.getElementById("full")!.onclick = () => void hooks.handle?.fullscreen();
document.getElementById("close")!.onclick = () => hooks.handle?.close();
