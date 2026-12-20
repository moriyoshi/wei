# wei web-to-Windows reference

Paths below are relative to the project root. Web components and pages are under `web/src/`. Screenshot names refer to `docs/images/web-ui/`. Treat this map as a design target for supported features. Check the current desktop implementation before claiming coverage.

## Screen map

| Task and evidence | Preserve in the native experience |
| --- | --- |
| Find a machine · `components/Shell.tsx`, `pages/Overview.tsx`, `components/EnvironmentCard.tsx`, `overview.png`, `overview-host.png` | Keep Overview and the environment list with running/total counts and selected indicator. Follow with Boxes, Activity and supported administration destinations. Keep host readiness independent of inventory loading. Group machine rows by environment under a source, state and More header. Preserve a visible connection indicator. |
| Scan a row · `components/MachineParts.tsx`, `.mrow` in `styles.css`, `environment.png` | Align machine name, kind and box, state or busy operation, usage figures, agent and copyable addresses. Place CPU, memory, disk and network trends to the right when space allows. Move trends below on narrower widths. Let port mappings and warnings wrap across the row. Keep row navigation separate from state, port and copy actions. |
| Inspect a machine · `pages/Machine.tsx`, `pages/machine/Overview.tsx`, `machine-overview.png` | Keep breadcrumb, machine name, type, state menu and More stable across sections. Follow the current tab order of Overview, Terminal, Screen, Logs, Telemetry, Snapshots and Configuration. Usage belongs in Overview. Pair Status with Ports and Folders when wide, stack when narrow. Keep provisioner results and output reachable. |
| Follow work · `pages/Activity.tsx`, `components/OperationLogView.tsx`, `activity.png`, `machine-operations.png` | Show recent operations newest first, scope, status, start and duration. Preserve environment/status filters where available. Link a busy machine to its exact operation. Offer Cancel only for running work. Distinguish accepting the request, executing it and finishing. Keep output selectable and preserve a reader's position when scrolled back. |
| Manage images and recovery · `pages/Boxes.tsx`, `pages/Box.tsx`, `components/EnvSnapshots.tsx`, `pages/machine/Snapshots.tsx`, `boxes.png`, `machine-snapshots.png` | Adding a box and launching a machine are separate actions. Show version and kind where names collide. Distinguish machine and environment snapshots. State which members are included and whether the set is complete. Explain data loss before restore, replacement or deletion. |
| Interact with guests · `pages/machine/TerminalTab.tsx`, `pages/machine/ScreenTab.tsx`, `machine-terminal.png`, `screen-in-use.png`, `screen-watching.png` | Keep focus ownership explicit and leave room for the entire surface. Switching views must not silently kill a session. Differentiate detaching from ending a shell, viewers from controllers, and watching from taking over. Keep takeover explicit. Separate native windows are appropriate when their title identifies both machine and environment. |
| Observe or administer · `pages/machine/Logs.tsx`, `pages/machine/Telemetry.tsx`, `pages/AiClients.tsx`, `pages/Tailnet.tsx` | Preserve machine scope, query ranges, filter state and data freshness. Differentiate missing data from a zero measurement. Keep sensitive records opt-in. Distinguish human sessions from MCP ownership. Explain permissions before changing access. |
| Connect · `docs/desktop.md`, `desktop/internal/session/`, `components/LoginScreen.tsx` | Keep automatic local connection, cancellation, retry and manual fallback. Give a stage-specific recovery action. After explicit sign-out, wait for a user action or a new app launch before connecting again. This Windows entry flow intentionally differs from the browser. |

## Visual system

Use `web/src/styles.css` for product values. The pairs below are light / dark reference swatches. Map by meaning to shared WinUI resources and refresh the pairs from source when the palette changes. Keep native focus rings and system contrast overrides. Evaluate contrast against the actual adjacent background, including selected and hovered surfaces.

| Role | Web reference | Windows treatment |
| --- | --- | --- |
| Canvas and cards | `--bg` #f4f3ef / #111514, `--surface` #ffffff / #1a1f1e | Warm neutral canvas, distinct card fill and subtle one-unit stroke. Start with existing theme brushes in `desktop/internal/ui/view.go`. Keep adjacent rows flush with shared dividers. |
| Selection | `--accent` #0d5f59 / #55c7bb, `--accent-soft` #dcefec / #17332f | Brand mark, small edge indicator and restrained selection fill. Pair selection with visible label weight and an accessible selected state. Preserve Windows accent behavior on standard controls. |
| Type | `--text`, `--muted`, `--mono` | Use Windows system text styles for the roles served by Krub on the web. Use a monospace face for machine identifiers, paths, ports and output. Use a secondary text brush for supporting information. Keep actionable text readable. |
| Machine states | `components/ui.tsx` and `.state` | Running uses success green, Suspended warning amber, Error red, Stopped and Not created neutral. Pair each with the product label and a distinct symbol. Keep busy progress and disconnected status separate from machine power state. |
| Charts | `--u1`, `--u2`, `--m1`…`--m8`, `web/shots/usage-*` | Preserve series order and units. Label series, provide accessible values, and add line styles or markers for contrast themes. Avoid changing chart colors with machine status. |

Use these as local starting points, adjusting for content. The web sidebar is about 233 CSS pixels at its default text size. Aim for comparable density with an expanded Windows pane, a 24 DIP page inset, 16 DIP card padding and 8 DIP internal gaps. Use native control geometry, larger radii on grouped surfaces and square joins inside lists. Keep imagery and screen content unobstructed. Avoid expensive translucency behind frequently changing data.

Adapt to available **window** width. Microsoft’s [responsive ranges](https://learn.microsoft.com/en-us/windows/apps/design/layout/screen-sizes-and-breakpoints-for-responsive-design) suggest expanded navigation from 1008 effective pixels, compact at 641–1007 and overlay at 640 or below. Treat these as candidates. Test at the web sidebar transition near 1024 too. Preserve navigation access, status, warning details and a usable action menu at any supported width.

## Command checks

Consult `web/src/lib/rules.ts`, `components/ActionBar.tsx`, `components/ActionDialogs.tsx`, `desktop/internal/ops/` and `api/openapi.yaml`. Check the current contract if they disagree.

- When action buttons are visible, Up takes precedence for startable machines and Resume for a suspended-only selection. A busy operation should change availability without rearranging controls. Explain disabled commands in a keyboard-reachable place.
- On machine headers, open lifecycle actions from state. More holds Provision, Package as a box and Destroy. Keep destructive actions last and separated. Running alone does not imply a guest terminal is ready. Inspect agent readiness separately.
- Environment Up normally skips machines without autostart. A direct action on one machine is explicit. List included and skipped machines and reject an empty or changed target set. Reconfirm if a refresh changes the selection.
- Match the web safeguard for environment-wide Destroy by requiring the environment name. Require the exact name even when only one machine is eligible in the environment. A command from a single machine page gets a named confirmation. Show affected instances and lost snapshots, deletion of retained logs and the effect on unused networks. Explain that synced host files remain. Preserve a safe cancel path and return focus. Use a disposable fake fixture for destructive tests.

## Verification examples

- Compare `shop/web` running and `lab/runner` busy at 1280×800, 1024×768 and 700×800 in effective content units. Check that changing sections leaves header commands in place. Check a snapped narrow view, long names, localized text, light/dark themes, Windows contrast themes, increased text size and 150% display scaling. Separate text scaling from display DPI. Use `web/e2e/machine-header.spec.ts`, `layout.spec.ts`, `fit.spec.ts`, `a11y.spec.ts` and `shots-ui.spec.ts` as scenario references.
- Example review finding — On a busy machine the state text vanishes during refresh, leaving no link to the operation. Keep the state menu in the same position, expose the operation name and View log, and test while the user has keyboard focus on the menu.
- Example safety case — In a disposable fixture, open environment Destroy while one machine is busy. Make it eligible before confirming. Verify that no newly eligible machine enters the pending request. Use `web/e2e/safety.spec.ts` and the desktop tests as references.
- For native code use `make desktop-check`, `make desktop-windows-amd64 desktop-windows-arm64` and `make desktop-fake` as applicable. Confirm layout, dialog results, focus, input and Narrator on interactive Windows. Keep evidence for the actual screen and state. Identify what remains unverified when that environment is unavailable.

## Microsoft guidance

Use [navigation](https://learn.microsoft.com/en-us/windows/apps/design/basics/navigation-basics) and [commanding](https://learn.microsoft.com/en-us/windows/apps/design/basics/commanding-basics) for placement and feedback. Consult [color](https://learn.microsoft.com/en-us/windows/apps/design/signature-experiences/color), [contrast themes](https://learn.microsoft.com/en-us/windows/apps/design/accessibility/high-contrast-themes), [geometry](https://learn.microsoft.com/en-us/windows/apps/design/signature-experiences/geometry) and [typography](https://learn.microsoft.com/en-us/windows/apps/design/signature-experiences/typography) for visual decisions. The product palette, page mapping and command rules above come from this repository.
