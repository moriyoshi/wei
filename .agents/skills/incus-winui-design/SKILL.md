---
name: incus-winui-design
description: Design, implement, or review wei’s native Go/WinUI 3 screens against its web UI and Microsoft Fluent guidance. Use for desktop visual fidelity, navigation, controls, adaptive layout, accessibility, or interaction parity.
---

# wei for Windows

A person moving from the browser to Windows should recognize the same environment, find the same command under the same conditions, and understand exactly what it will affect. Preserve the compact inventory, visual hierarchy, terminology, and safeguards. Use native Windows input, focus, scaling, and accessibility conventions.

## Establish the comparison

1. Work from the wei repository root. Read its agent guide and check the journal for the feature. Follow the requested scope. A design review should produce findings, while an implementation request should include changes and checks.
2. Locate the route in `web/src/app.tsx`. Read the page, shared components and relevant tests. Inspect a matching screenshot in `docs/images/web-ui/` or `web/shots/`. Use [the screen map and acceptance cases](references/web-parity.md) to pick the closest evidence. Resolve conflicts using current code and tests for behavior, the API contract for capabilities, and the user's explicit design choices.
3. Compare with `desktop/internal/ui/`, the controller in `desktop/internal/app/` and the corresponding Go client calls. Identify the page's main task, which data must stay in view, the scope of each action, and one failure or busy state. Distinguish missing functionality from a presentation difference. Avoid adding unwired commands to match a screenshot.

## Translate the design

- **Hierarchy.** Preserve the selected environment, machine identity, status and actions above details. Prefer compact, aligned rows inside a shared surface. Keep identity and state visible as space tightens. Use one clearly emphasized next action where the web task has one. Reserve secondary and dangerous commands for their existing contextual menus.
- **Windows conventions.** Use a native navigation pane, labeled commands, menus and accessible dialogs where supported. Verify events and results against `github.com/moriyoshi/go-winui/reactor` and its examples at the version pinned in `desktop/go.mod` before selecting controls. A visible XAML element alone does not prove its interaction works. A focused inline confirmation with a cancel path can preserve the flow when dialog callbacks are unavailable.
- **Theme and scale.** Apply the token mappings in the reference. For palette changes run `python3 <skill-dir>/scripts/web_tokens.py` from the repository root, replacing `<skill-dir>` with the directory containing this file. Keep the product’s teal selection, distinct status meanings and chart ordering recognizable. Respect theme changes, contrast themes, system text scaling and reduced motion. Test native focus, hover, pressed and disabled states.
- **Live changes.** Keep edits, keyboard focus, scroll position, session surfaces and the selected record stable during refresh. Bind actions to stable identities and recheck targets before dispatch. Keep networking off the UI thread. Use the existing Reactor dispatcher and coalescing approach in `shell_windows.go`. Update text in place when the structure is unchanged.
- **Data handling.** Keep XAML, command tags and control names app-owned. Pass runtime text through the existing `view.text` and `SetText` path. Treat guest output as data. Keep login links, credentials, private log text and clipboard contents out of review artifacts.

## Check and report

Compare matched data, state, theme and effective content size on both clients. Inspect the wide layout and a constrained one. Check keyboard-only use, accessible names and reading order, visible focus and return focus, contrast, and a live update while a command is open. Select additional cases from the reference. For code changes, run the applicable desktop checks and repository checks. Record which tests, screenshots and interactive Windows behaviors were actually observed. Builds and web tests alone cannot establish native fidelity.

For reviews, lead with actionable mismatches. Give the screen and state, observed difference, user impact, source evidence, suggested correction and a way to verify it. For implementations, report intentional native deviations and unverified behavior. Keep any unrelated feature gaps separate.

Use Microsoft’s [Windows design guidelines](https://learn.microsoft.com/en-us/windows/apps/design/guidelines-overview) as the source for platform choices. The reference links specific topics and identifies local defaults.

## Example requests

- “Bring machine details closer to the web UI.” Start with the machine header, the tab order, and the Overview's Status pane (it holds the state pull-down; Provisioners, SSH and Other actions hold the rest). Check the same machine running, busy and stopped. Preserve the ability to inspect a busy operation.
- “Audit the native overview.” Compare the same inventory in both clients, identify the highest-impact scanning and navigation differences, and report findings without editing the UI.
