# wei Desktop · requirements and WinUI delivery plan

**First acceptance test.** Find a stopped machine, start it, follow the operation, inspect the result and return to the same machine. Include the busy, failed and disconnected paths in that first build. This exercises the shell, inventory, command eligibility, live data and navigation with a single testable outcome.

The dossiers describe the baseline on 22 December 2026. The web client supplies evidence of user tasks. The [API](../../api/openapi.yaml) determines effects, identity and lifecycle. The [current Desktop](../internal/ui) establishes what can be kept. Each dossier separates those findings from proposed Windows interactions and acceptance checks.

## Preview implementation

| Area | Implemented | Check next |
|---|---|---|
| Shell and connection | Automatic local login, session expiry, adaptive navigation, Back, Alt+Left and F5 | Narrator, high contrast, focus and scroll restoration after live changes |
| Inventory and safety | Independent inventory and host status, trends, scoped menus, target review, readiness recheck for lifecycle submissions | Change eligibility from another client during review |
| Activity | Environment history, status filters, list and detail, bounded output by source, pause, copy, save and cancellation | Reconnect to a long operation while reading earlier output |
| Boxes | Image details, launch options, removal and Windows ISO upload, edition and licence review | Real VM install, interrupted large upload and recovery |
| Machine | Overview and usage, configuration, SSH details, snapshots, live log filters, traces and metrics | Long-running collection, retention and restore on a disposable machine |
| Sessions | Embedded terminals and screens, optional separate windows, watch and takeover, app and command launch, live windows, keyboard layouts, picture settings, performance counters, full screen, PNG, sound and directional clipboard controls | Live audio and clipboard, guest resize, mixed DPI and sustained motion. Key presses are paired. Terminal sessions use separate windows |
| Administration | AI client setup and watch, Tailnet keys, defaults, membership and per-machine results | Multi-client contention and partial failures on a configured host |

The shell composes WinUI controls for the pane and uses inline command reviews. References below to NavigationView and dialogs describe design targets. The preview follows the system theme and accent. The [test guide](../README.md) separates fake-daemon integration from interactive Windows fixtures. The latter exercise synthetic data on x64. ARM64 has build and vet coverage.


## Page index

The [router](../../web/src/app.tsx) declares nine primary route patterns, one host alias and one fallback. The sign-in gate, transient workflows and machine sections also need specifications, even without distinct URLs.

| Entry | Question to answer | Proposed Windows surface | Dossier |
|---|---|---|---|
| Start, session expiry, Connection | Can I access this daemon, and what needs fixing? | Automatic connection, focused recovery, one footer destination | [Shell](shell.md) |
| All pages, unknown destination | Where am I and how do I get back? | Left navigation, Back, connection status, parent recovery | [Shell](shell.md) |
| `/`, `/host` | Is the host ready and which projects need attention? | Overview, expandable host details and grouped inventory | [Inventory](inventory.md) |
| `/environments/:env` | What belongs to this project and what would a group action affect? | Scoped machine list, snapshots, membership and history | [Inventory](inventory.md) |
| `/environments/:env/machines/:machine/:tab?` | What can I do with this machine now? | Stable header and seven local sections | [Machine pages](machines.md) |
| `/boxes` | Which images can I use or add? | Library with Add, Windows import and contextual actions | [Management](management.md) |
| `/boxes/:id` | Is this the right image, what uses it and what will launch? | Image record with related machines and launch form | [Management](management.md) |
| `/activity` | What is running or failed across clients? | Filtered list with a selected record | [Activity](activity.md) |
| `/activity/:id` | Where did this operation stop and what did each machine report? | Read-only log, progress and scoped commands | [Operation detail](activity.md) |
| `/ai/:id?` | What can clients access and what are they doing? | Client inventory, connection instructions and read-only watch | [Management](management.md) |
| `/tailnet` | What is joined and how do defaults affect machines? | Service status, keys, devices and scoped settings | [Management](management.md) |

The [machine route](../../web/src/pages/Machine.tsx) has Overview, Terminal, Screen, Logs, Telemetry, Snapshots and Configuration. Usage and provisioning Operations belong to Overview. Guest Logs and an operation's output are different records. Console is a Screen mode. A separate terminal or viewer window can stay open while the operator inspects another page.

## What fidelity means here

For each command, preserve **who can use it, its exact targets, its effect, the information needed to decide, and the route to recovery**. Preserve the names people recognize across the CLI and web client. Allow Windows to determine placement, density, keyboard interaction and presentation. Keep the automatic local sign-in and the Windows theme and accent. No theme switch.

| Design decision | Why it fits this task | How to verify it |
|---|---|---|
| [NavigationView](https://learn.microsoft.com/en-us/windows/apps/develop/ui/controls/navigationview) for destinations, Back for history | Project names change live. A machine remains under its project. | Reorder projects while focused. Navigate to a log and back without losing the machine or scroll position. |
| [List and details](https://learn.microsoft.com/en-us/windows/apps/develop/ui/controls/list-details) for Activity and Boxes | Users compare records, then inspect one. Show both where they fit, one at a time in a snapped window. | Resize with a selection, preserve the ID, then Back to the same row. Keep a lengthy launch form on its own page. |
| [Command bars](https://learn.microsoft.com/en-us/windows/apps/develop/ui/controls/command-bar) and contextual menus | Put the likely next action near its target. Keep uncommon and dangerous commands in a labeled menu. | Scope is spoken by Narrator. Explain unavailable actions. Repeat eligibility checks at submission. |
| [InfoBar](https://learn.microsoft.com/en-us/windows/apps/develop/ui/controls/infobar) for a condition that remains actionable | Recovery from an outage belongs near the affected resource. | Reconnect without stacking notices, replacing a form or interrupting a live session. |
| [Dialogs](https://learn.microsoft.com/en-us/windows/apps/develop/ui/controls/dialogs-and-flyouts/dialogs) for short consequential decisions | A deletion needs its target, impact and safe escape. Multi-step imports and settings require room to recover. | Escape and Cancel do nothing. Restore invoking focus. If the target changes, invalidate the review. |

These are proposed patterns. The [pinned go-winui revision](../go.mod) determines which controls can be fully operated. [Its event table](https://github.com/moriyoshi/go-winui/blob/0de3fbba2946/docs/reactor.md) documents selection events for list and combo controls. Do a Windows interaction test before committing to NavigationView, dialog results, file pickers or masked inputs. Loading XAML alone proves too little.

### Where the Windows design should diverge

| Observed constraint | Decision |
|---|---|
| The [current desktop command path](../internal/app/app.go) compares machine names but does not recheck Incus readiness. The [web rules](../../web/src/api/queries.ts) assume readiness while the host report is pending. | Show inventory while host facts load. Hold Incus-dependent commands until readiness is known, explain why, and let the user retry the host query. Keep inspection and recovery available. |
| The [browser confirmation](../../web/src/pages/machine/Logs.tsx) speaks of deleting lines. The [API](../../api/openapi.yaml) documents deletion of the machine's logs, traces and metrics under setMachineTelemetry. | Name all three kinds of data and the machine before confirmation. Invalidate all three views on success. |
| [Browser launch suggestions](../../web/src/api/actions.ts) use the most recently added box. Two clients can add boxes concurrently. | Only suggest a specific launch when the completed operation can be tied to its image. Otherwise open Boxes for explicit selection. |
| [Desktop activity](../internal/ui/activity_windows.go) filters the last 100 global records in memory. | Request the selected environment's history from the daemon before filtering by status. Do not infer zero results from unrelated global history. |

## First build to review

Use the existing disconnected [Windows fixture](../internal/ui/layout_windows_test.go) for presentation and [fake daemon](../internal/app/app_test.go) for actual outcomes. Keep the same disposable project across steps. Add a stopped machine if the fixture needs one.

1. **Discover.** Overview shows readiness, environment names and running counts. Select the project. Keep the machine name, text state and primary command together at every width. Expand host facts without pushing an active command out from under the pointer.
2. **Decide.** Open the stopped machine. Identify its environment, type and current state. Offer Up only when eligible. Flip host readiness or attach another operation before submission. Explain the blocker, make no request and offer the blocking log when available.
3. **Act.** Run Up once. Keep the user on the machine. Show the accepted operation and View log. A refused request keeps its context. A conflict links to the actual competing ID.
4. **Observe.** Open that log, interrupt the stream, reconnect and finish. A second operation must not redirect the reader. Exercise cancellation and a failed run with a selectable cause.
5. **Return.** Back restores the same machine and focus. Success now exposes running commands. If the machine was removed, explain it and offer its parent. Repeat with keyboard only, snapped and wide, and with Windows contrast enabled.

## Implementation order

Each row should be reviewable on its own. Deliver the first five steps above through stages 0–2 before expanding the page count.

| Stage | Build and reuse | Completion evidence |
|---|---|---|
| 0 · Guardrails and binding checks | Add table-driven eligibility and confirmation tests under [ops](../internal/ops) and [app](../internal/app). Recheck connected state, known readiness, target identity and busy state. Exercise native selection, Back, overlay dismissal, focus return and dialog completion in a minimal fixture. | Incus becomes unready during review and no mutation is sent. A control decision log records working events and fallback for each unsupported interaction. |
| 1 · Shell and page lifetime | Introduce a typed destination and history in [ui](../internal/ui). Route existing pages through it one at a time. Split connection, host, inventory and activity load states. Keep the [session watcher](../internal/session) and UI-thread dispatcher. Implement the [shell](shell.md) states and recovery. | Auto-connect, expiry, repeated Back, deleted target and background refresh pass. Keyboard and Narrator can reach the same destinations. |
| 2 · First complete workflow | Deliver Overview → Environment → Machine Overview → Up → Activity detail → Back. Share the row, target rules, operation links and cancellation. Separate the selected log from newly submitted work. | Demonstrate all five steps against fixtures. Record the actual target IDs and request counts in tests. Verify data freshness and no duplicate output after a stream break. |
| 3 · Inventory and recovery | Complete lifecycle options, project metadata, host and agent details, usage, ports, configuration, environment and machine snapshots. Complete Activity filters, export and scoped history. | Pass [inventory](inventory.md) and [activity](activity.md) cases including stale confirmations, partial snapshots and a busy neighboring environment. |
| 4 · Images and launch | Deliver Boxes → detail → add or replace → launch. Add Windows media selection, upload, edition and licence review after picker and secret entry checks. | Daemon validation retains the form. Verify full image ID, licence hash, cancellation, ambiguous completion and newly created environment. |
| 5 · Sessions and observability | Keep existing [terminal](../internal/terminal), [viewer](../internal/viewer) and [display](../internal/display) implementations while changing their entry points. Complete reconnect, watch, clipboard, audio, Logs and Telemetry in separately reviewable changes. | Run the [machine checks](machines.md). Confirm read-only watches send no input. Verify deletion names logs, traces and metrics. Repeat GPU, bitmap, input and mixed-DPI tests on Windows. |
| 6 · Administration | Implement AI clients with scoped command generation and session watches. Implement Tailnet service, keys, devices, then environment and machine editors using shared state. | Pass [management checks](management.md) for secret clearing, ownership, refusal, partial success and removal. Verify no cross-environment mutations. |

Picker and secret-entry experiments can run during stage 1. If a required event is missing, keep the working accessible pane or inline review and isolate a minimal upstream binding change. Never infer consent from a dialog closing, read secrets through a plain text field, or ship an action that only changes its appearance.

## Engineering and review rules

- **Preserve functioning code.** Keep the Go client, session exchange, transport, decoder, terminal emulation and rendering paths. Replace pages behind the same destinations. Retire the old rendering path only after the workflow passes. Avoid a simultaneous backend rewrite.
- **Use identity throughout.** Store session generation, destination kind and applicable resource IDs. Keep history separate from transient forms and confirmations. Scope asynchronous reads to the page or owned session, discard late results, and clear sensitive state on sign-out. Keep the framework callback within its UI turn.
- **Separate updates.** Track loading, success, empty, stale and error for each independent resource. An unavailable trend must not hide the machine. Update values in place. Coalesce bursts and keep network work off the UI thread. Dispose of watches when their last consumer leaves.
- **Verify each delivery.** Add portable state and request tests, fake-daemon integration for supported behaviors, then an interactive Windows fixture with keyboard, Narrator, light, dark, contrast, 150% scaling, long names and a live update during editing. Check effective widths near 1265, 685 and 465 DIPs. Compare the same state and data with web evidence. Record actual outcomes and outstanding gaps. Follow [Desktop build and test instructions](../README.md).
- **Keep the scope visible.** This inventory follows existing web routes. The tray launcher's distribution setup and planned egress approvals have separate requirements. Include the currently untracked Desktop module in version control before relying on a clean-checkout build. This plan changes no package or daemon contract.
