import type { JSX } from "solid-js";

type P = { size?: number; class?: string };

function svg(path: JSX.Element, p: P, fill = false) {
  const s = p.size ?? 16;
  return (
    <svg
      width={s}
      height={s}
      viewBox="0 0 16 16"
      fill={fill ? "currentColor" : "none"}
      stroke={fill ? "none" : "currentColor"}
      stroke-width="1.6"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"

      class={p.class}
    >
      {path}
    </svg>
  );
}

export const IconRunning = (p: P) =>
  svg(
    <>
      <circle cx="8" cy="8" r="6.2" />
      <path d="M6.5 5.2 11 8l-4.5 2.8z" fill="currentColor" />
    </>,
    p,
  );
export const IconPoweroff = (p: P) =>
  svg(
    <>
      <path d="M8 2v6" />
      <path d="M4.6 4.4a5.5 5.5 0 1 0 6.8 0" />
    </>,
    p,
  );
export const IconSaved = (p: P) =>
  svg(
    <>
      <circle cx="8" cy="8" r="6.2" />
      <path d="M6.3 5.5v5M9.7 5.5v5" />
    </>,
    p,
  );
export const IconNotCreated = (p: P) => svg(<circle cx="8" cy="8" r="6.2" stroke-dasharray="2.2 2.2" />, p);
export const IconError = (p: P) =>
  svg(
    <>
      <path d="M8 2 14.5 13.5h-13z" />
      <path d="M8 6.5v3.2M8 11.6v.1" />
    </>,
    p,
  );
export const IconWarn = IconError;
export const IconInfo = (p: P) =>
  svg(
    <>
      <circle cx="8" cy="8" r="6.2" />
      <path d="M8 7.2v4M8 4.9v.1" />
    </>,
    p,
  );
export const IconCheck = (p: P) =>
  svg(
    <>
      <circle cx="8" cy="8" r="6.2" />
      <path d="m5.3 8.2 1.8 1.8 3.6-3.8" />
    </>,
    p,
  );
export const IconCross = (p: P) =>
  svg(
    <>
      <circle cx="8" cy="8" r="6.2" />
      <path d="m5.8 5.8 4.4 4.4M10.2 5.8l-4.4 4.4" />
    </>,
    p,
  );
export const IconCancel = (p: P) =>
  svg(
    <>
      <circle cx="8" cy="8" r="6.2" />
      <path d="M4.5 4.5l7 7" />
    </>,
    p,
  );
export const IconClock = (p: P) =>
  svg(
    <>
      <circle cx="8" cy="8" r="6.2" />
      <path d="M8 4.6V8l2.4 1.4" />
    </>,
    p,
  );
export const IconSpinner = (p: P) =>
  svg(<path d="M8 1.8a6.2 6.2 0 1 0 6.2 6.2" />, {
    ...p,
    class: `spin ${p.class ?? ""}`,
  });
export const IconMenu = (p: P) => svg(<path d="M2.5 4.5h11M2.5 8h11M2.5 11.5h11" />, p);
export const IconMore = (p: P) =>
  svg(
    <>
      <circle cx="3.5" cy="8" r="1" />
      <circle cx="8" cy="8" r="1" />
      <circle cx="12.5" cy="8" r="1" />
    </>,
    p,
    true,
  );
export const IconChevron = (p: P) => svg(<path d="m4 6 4 4 4-4" />, p);
export const IconExternal = (p: P) =>
  svg(<path d="M9.5 2.5h4v4M13.5 2.5 7.5 8.5M6.5 3.5h-3a1 1 0 0 0-1 1v8a1 1 0 0 0 1 1h8a1 1 0 0 0 1-1v-3" />, p);
export const IconEnvs = (p: P) =>
  svg(
    <>
      <rect x="2" y="2.5" width="12" height="4.5" rx="1" />
      <rect x="2" y="9" width="12" height="4.5" rx="1" />
    </>,
    p,
  );
export const IconFolder = (p: P) =>
  svg(<path d="M2 4.5a1 1 0 0 1 1-1h3l1.5 1.8H13a1 1 0 0 1 1 1V12a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1z" />, p);
export const IconFile = (p: P) =>
  svg(
    <>
      <path d="M4 2h5.5L13 5.5V13a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V3a1 1 0 0 1 1-1z" />
      <path d="M9.5 2v3.5H13M5.5 8.5h5M5.5 11h5" />
    </>,
    p,
  );
export const IconSend = (p: P) => svg(<path d="M14 2 7 9M14 2l-4.5 12L7 9 2 6.5z" />, p);
export const IconBox = (p: P) =>
  svg(
    <>
      <path d="M2.5 5 8 2.5 13.5 5v6L8 13.5 2.5 11z" />
      <path d="M2.5 5 8 7.5 13.5 5M8 7.5v6" />
    </>,
    p,
  );
export const IconActivity = (p: P) => svg(<path d="M1.5 8h3l2-5 3 10 2-5h3" />, p);
export const IconTailnet = (p: P) =>
  svg(
    <>
      <circle cx="3.5" cy="3.5" r="1.5" />
      <circle cx="12.5" cy="3.5" r="1.5" />
      <circle cx="3.5" cy="12.5" r="1.5" />
      <circle cx="12.5" cy="12.5" r="1.5" />
      <circle cx="8" cy="8" r="1.5" />
    </>,
    p,
  );
export const IconShield = (p: P) =>
  svg(
    <>
      <path d="M8 1.6 13.4 3.6v4c0 3.1-2.2 5.4-5.4 6.8-3.2-1.4-5.4-3.7-5.4-6.8v-4z" />
      <path d="M5.6 8l1.8 1.8 3-3.4" />
    </>,
    p,
  );
export const IconHost = (p: P) =>
  svg(
    <>
      <rect x="2" y="3" width="12" height="8" rx="1" />
      <path d="M5.5 13.5h5M8 11v2.5" />
    </>,
    p,
  );
export const IconBot = (p: P) =>
  svg(
    <>
      <rect x="3" y="5.5" width="10" height="7" rx="1.5" />
      <path d="M8 5.5V3M6 9v.1M10 9v.1M1.8 8.5v1.5M14.2 8.5v1.5" />
    </>,
    p,
  );
export const IconLogout = (p: P) =>
  svg(<path d="M6.5 2.5h-3a1 1 0 0 0-1 1v9a1 1 0 0 0 1 1h3M10 5l3 3-3 3M13 8H6" />, p);
export const IconCopy = (p: P) =>
  svg(
    <>
      <rect x="5.5" y="5.5" width="8" height="8" rx="1" />
      <path d="M10.5 3.5v-1h-8v8h1" />
    </>,
    p,
  );
export const IconDownload = (p: P) => svg(<path d="M8 2.5v8M4.5 7.5 8 11l3.5-3.5M2.5 13.5h11" />, p);
export const IconPlus = (p: P) => svg(<path d="M8 3v10M3 8h10" />, p);
export const IconTrash = (p: P) => svg(<path d="M3 4.5h10M6.5 4.5v-2h3v2M4.5 4.5l.6 8.5h5.8l.6-8.5" />, p);
export const IconStop = (p: P) => svg(<rect x="3.5" y="3.5" width="9" height="9" rx="1.4" fill="currentColor" />, p);
export const IconPlay = (p: P) => svg(<path d="M5 3 12.6 8 5 13z" fill="currentColor" />, p);
export const IconMonitor = (p: P) =>
  svg(
    <>
      <rect x="1.8" y="2.5" width="12.4" height="8.3" rx="1.2" />
      <path d="M5.5 13.5h5M8 10.8v2.7" />
    </>,
    p,
  );
export const IconSun = (p: P) =>
  svg(
    <>
      <circle cx="8" cy="8" r="2.7" />
      <path d="M8 1.5v1.6M8 12.9v1.6M1.5 8h1.6M12.9 8h1.6M3.4 3.4l1.1 1.1M11.5 11.5l1.1 1.1M12.6 3.4l-1.1 1.1M4.5 11.5l-1.1 1.1" />
    </>,
    p,
  );
export const IconMoon = (p: P) => svg(<path d="M13.4 9.8A5.6 5.6 0 0 1 6.2 2.6a5.6 5.6 0 1 0 7.2 7.2z" />, p);
/** A window with its left panel: the sidebar. */
export const IconSidebar = (p: P) =>
  svg(
    <>
      <rect x="2" y="3" width="12" height="10" rx="1.4" />
      <path d="M6 3v10" />
    </>,
    p,
  );
/** Four corners: full screen. */
export const IconFullscreen = (p: P) => svg(<path d="M2.5 6V2.5H6M10 2.5h3.5V6M13.5 10v3.5H10M6 13.5H2.5V10" />, p);
/** A camera: a picture of the screen. */
export const IconSound = (p: P) =>
  svg(
    <>
      <path d="M2.5 6h2.5l3-2.5v9L5 10H2.5z" />
      <path d="M10.5 5.5a3.5 3.5 0 0 1 0 5" />
      <path d="M12.3 3.8a6 6 0 0 1 0 8.4" />
    </>,
    p,
  );
export const IconSoundOff = (p: P) =>
  svg(
    <>
      <path d="M2.5 6h2.5l3-2.5v9L5 10H2.5z" />
      <path d="M10.5 6l3.5 4M14 6l-3.5 4" />
    </>,
    p,
  );
export const IconCamera = (p: P) =>
  svg(
    <>
      <path d="M2.5 5h2.2l1-1.5h4.6l1 1.5h2.2v8h-11z" />
      <circle cx="8" cy="8.7" r="2.3" />
    </>,
    p,
  );
/** A keyboard: type in the screen. */
export const IconKeyboard = (p: P) =>
  svg(
    <>
      <rect x="1.5" y="4" width="13" height="8.5" rx="1.2" />
      <path d="M4 6.6h.01M6.6 6.6h.01M9.4 6.6h.01M12 6.6h.01M4 8.6h.01M12 8.6h.01M5.5 10.4h5" />
    </>,
    p,
  );
/** A clipboard: sharing the clipboard. */
export const IconClipboard = (p: P) =>
  svg(
    <>
      <path d="M5.5 3H4a1 1 0 0 0-1 1v9.5a1 1 0 0 0 1 1h8a1 1 0 0 0 1-1V4a1 1 0 0 0-1-1h-1.5" />
      <rect x="5.5" y="1.8" width="5" height="2.6" rx="0.6" />
    </>,
    p,
  );
export const IconKey = (p: P) =>
  svg(
    <>
      <circle cx="5.2" cy="10.8" r="2.7" />
      <path d="M7.2 8.9 13.4 2.7M11 5.1l1.9 1.9M9.2 6.9l1.5 1.5" />
    </>,
    p,
  );
