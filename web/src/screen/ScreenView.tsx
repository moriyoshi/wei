import { createEffect, onCleanup, onMount } from "solid-js";
import { ScreenController } from "./controller";
import type { ScreenViewProps } from "./types";
import "./screen.css";

/**
 * A machine's graphical screen: a console or a desktop. The picture is decoded by Go compiled to
 * WebAssembly in a Web Worker and painted into an OffscreenCanvas; this component only owns the
 * box it is shown in. The wasm is fetched when the component is mounted, not before.
 *
 * It does not know about the daemon's API: it is given the channel URL (with its ticket).
 */
export default function ScreenView(p: ScreenViewProps) {
  let host!: HTMLDivElement;
  let canvas!: HTMLCanvasElement;
  let ctl: ScreenController | undefined;

  onMount(() => {
    ctl = new ScreenController(host, canvas, {
      session: p.session,
      clipboard: !!p.clipboard,
      fit: p.fit ?? "scale",
      picture: p.picture ?? "balanced",
      readOnly: !!p.readOnly,
      onState: (s) => p.onState?.(s),
      onNotice: (m) => p.onNotice?.(m),
      onNoticeGone: (m) => p.onNoticeGone?.(m),
      onFocusChange: (f) => p.onFocusChange?.(f),
      onProgress: (x) => p.onProgress?.(x),
      onSoundAvailable: (a) => p.onSoundAvailable?.(a),
      onSoundEnd: (m) => p.onSoundEnd?.(m),
      onLeave: p.onLeave ? () => p.onLeave?.() : undefined,
    });
    p.ref?.(ctl.handle);
    ctl.start();
  });
  createEffect(() => ctl?.setFit(p.fit ?? "scale"));
  createEffect(() => ctl?.setClipboard(!!p.clipboard));
  createEffect(() => ctl?.setPicture(p.picture ?? "balanced"));
  createEffect(() => ctl?.setSound(!!p.sound));
  createEffect(() => ctl?.setSoundLevel(p.soundVolume ?? 1, !!p.soundMuted));
  createEffect(() => ctl?.handle.setActive(p.active ?? true));
  onCleanup(() => ctl?.destroy());

  return (
    <div ref={host} class="screen-view" data-fit={p.fit ?? "scale"} data-readonly={p.readOnly ? "" : undefined}>
      {/* role="application": a screen reader that meets a focused canvas that takes every key must pass the keys on
          to the page (as it does for an application) and not use them for its own reading commands, which an "img"
          would leave it free to do. The name says what it is; the hint under the screen says how to leave it. */}
      {p.readOnly ? (
        <canvas
          ref={canvas}
          class="screen-canvas"
          role="img"
          aria-label={
            p.session.kind === "desktop"
              ? "Desktop screen, a view that takes no keys"
              : "Console screen, a view that takes no keys"
          }
        />
      ) : (
        <canvas
          ref={canvas}
          class="screen-canvas"
          role="application"
          aria-roledescription="remote screen"
          aria-label={p.session.kind === "desktop" ? "Desktop screen" : "Console screen"}
        />
      )}
    </div>
  );
}
