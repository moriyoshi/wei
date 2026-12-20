import { createMemo, createSignal, For, Show } from "solid-js";
import { useEnvironments, useMcpTokens } from "../../api/queries";
import {
  CLIENTS,
  type ClientId,
  distributionProblem,
  isLoopbackHost,
  localArgv,
  mcpUrl,
  onWindows,
  portOf,
  PROGRAM,
  SERVER_NAME,
  type ShellKind,
  TOKEN_LIFETIMES,
  TOKEN_NAME_MAX,
  tokenCreateCommand,
  tokenNameProblem,
  tokenProblem,
  tunnelCommand,
  type Way,
  WAYS,
  wslArgv,
} from "../../lib/connect";
import { CHECKS, clientFailures, httpBlocks, stdioBlocks, usesShell } from "./ClientBlocks";
import { cleanText } from "../../lib/screen";
import { CodeBlock } from "../CodeBlock";
import { Notice } from "../ui";

/**
 * What the person has chosen on the way to a working connection, kept by the page so that the section can be opened from
 * elsewhere on it (the token list points here) and keeps what was chosen while it is folded.
 */
export function createConnectState() {
  const [folded, setFolded] = createSignal<boolean | undefined>(); // the person's own choice, once made
  const [way, setWay] = createSignal<Way>(onWindows(navigator.userAgent) ? "wsl" : "local");
  return { folded, setFolded, way, setWay };
}
export type ConnectState = ReturnType<typeof createConnectState>;

function Radios<T extends string>(p: {
  legend: string;
  name: string;
  value: T;
  onChange: (v: T) => void;
  options: { id: T; label: string; hint?: string }[];
  row?: boolean;
}) {
  return (
    <fieldset class="stack">
      <legend class="label">{p.legend}</legend>
      <div classList={{ "row gap-x-5": !!p.row, stack: !p.row }}>
        <For each={p.options}>
          {(o) => (
            <label class="row gap-2 flex-nowrap items-start">
              <input
                type="radio"
                name={p.name}
                value={o.id}
                checked={p.value === o.id}
                onChange={() => p.onChange(o.id)}
                class="mt-1"
              />
              <span>
                {o.label}
                <Show when={o.hint}>
                  <span class="hint block">{o.hint}</span>
                </Show>
              </span>
            </label>
          )}
        </For>
      </div>
    </fieldset>
  );
}

/** Whether the section is open: the person's own choice, else what the page decided once (see AiClientsPage). */
export const connectOpen = (st: ConnectState, startOpen: () => boolean | undefined) =>
  st.folded() === undefined ? (startOpen() ?? false) : !st.folded();

export function ConnectSection(p: { state: ConnectState; open: () => boolean }) {
  const st = p.state;
  const open = p.open;
  return (
    <section class="stack gap-2.5" aria-labelledby="ai-connect">
      <div class="row row-between mt-5">
        <h2 id="ai-connect" class="section-title" tabindex="-1">
          Connect a client
        </h2>
        <button
          type="button"
          class="btn small"
          aria-expanded={open()}
          aria-controls="ai-connect-body"
          onClick={() => st.setFolded(open())}
        >
          {open() ? "Hide" : "How to connect"}
        </button>
      </div>
      <Show when={open()} fallback={<p class="m-0 muted">Commands and files to copy, for your AI client.</p>}>
        <div id="ai-connect-body" class="card">
          <div class="card-body stack gap-4">
            <ConnectBody state={st} />
          </div>
        </div>
      </Show>
    </section>
  );
}

function ConnectBody(p: { state: ConnectState }) {
  const st = p.state;
  const [client, setClient] = createSignal<ClientId>("claude-code");
  const [distro, setDistro] = createSignal("");
  const [shell, setShell] = createSignal<ShellKind>(onWindows(navigator.userAgent) ? "powershell" : "sh");
  const envs = useEnvironments();
  const tokens = useMcpTokens();

  // The token form.
  const [picked, setPicked] = createSignal<string[] | undefined>(); // undefined until the person chooses: then the first environment
  const [every, setEvery] = createSignal(false);
  const [terminal, setTerminal] = createSignal(true);
  const [screenOn, setScreenOn] = createSignal(false);
  const [observeOn, setObserveOn] = createSignal(false);
  const [expires, setExpires] = createSignal("30d");
  const [label, setLabel] = createSignal("");

  const envNames = () => (envs.data ?? []).map((e) => e.name);
  const chosen = () => (every() ? ["*"] : (picked() ?? envNames().slice(0, 1)));
  const toggleEnv = (name: string, on: boolean) => {
    const cur = picked() ?? envNames().slice(0, 1);
    setPicked(on ? [...cur.filter((n) => n !== name), name] : cur.filter((n) => n !== name));
  };
  const choice = () => ({
    environments: chosen(),
    allow: [
      ...(terminal() ? (["terminal"] as const) : []),
      ...(screenOn() ? (["screen"] as const) : []),
      ...(observeOn() ? (["observe"] as const) : []),
    ],
    expires: expires(),
    name: label(),
  });
  const problem = () => tokenProblem(choice());
  const labelProblem = () => tokenNameProblem(label());

  const url = () => mcpUrl(location);
  const dProblem = () => distributionProblem(distro());
  const argv = () => (st.way() === "wsl" ? wslArgv(distro()) : localArgv());
  const stdioShell = (): ShellKind => (st.way() === "wsl" ? "powershell" : "sh");

  const files = createMemo(() => {
    const w = st.way();
    if (w === "http") return httpBlocks(client(), url(), shell());
    if (dProblem() && w === "wsl") return undefined;
    return stdioBlocks(client(), argv(), stdioShell(), w === "wsl");
  });

  const loopback = () => isLoopbackHost(location.hostname);
  const port = () => portOf(location);

  return (
    <>
      <p class="m-0">
        Choose where your AI client runs and which one it is, then copy what is shown. It gets a terminal in your
        machines, with the screen permission their desktop, and with the observation permission their logs, traces and
        metrics, for as long as you let it.
      </p>

      <Radios
        legend="Where does your AI client run?"
        name="connect-way"
        value={st.way()}
        onChange={(v) => st.setWay(v)}
        options={WAYS}
      />

      <Show when={st.way() === "wsl"}>
        <div class="field">
          <label for="connect-distro">WSL distribution</label>
          <input
            id="connect-distro"
            class="input mono max-w-sm"
            value={distro()}
            onInput={(e) => setDistro(e.currentTarget.value)}
            placeholder="Ubuntu"
            autocomplete="off"
            spellcheck={false}
            aria-invalid={dProblem() ? "true" : undefined}
            aria-describedby="connect-distro-help"
          />
          <span id="connect-distro-help" class="hint">
            The name that <span class="mono">wsl.exe -l</span> shows for the one with the product in it. Left empty, the
            default distribution is used.
          </span>
          <Show when={dProblem()}>
            {(m) => (
              <span class="field-error" role="alert">
                {m()}
              </span>
            )}
          </Show>
        </div>
      </Show>

      <Show when={st.way() === "http"}>
        <HttpFacts loopback={loopback()} port={port()} url={url()} tokensNone={tokens.data?.length === 0} />
        <fieldset class="stack">
          <legend class="label">Make a token</legend>
          <p class="hint m-0">
            This page never makes a token: a stolen web login must not be able to. Fill in what it may do; the command
            it builds is run on the machine that runs the daemon, in a terminal, and prints the token once.
          </p>
          <fieldset class="stack">
            <legend class="label">Environments it may use</legend>
            <Show
              when={envNames().length > 0}
              fallback={
                <p class="hint m-0">
                  No environment exists yet. A token for every environment also covers ones made later.
                </p>
              }
            >
              <For each={envNames()}>
                {(n) => (
                  <label class="row gap-2 flex-nowrap">
                    <input
                      type="checkbox"
                      checked={!every() && chosen().includes(n)}
                      disabled={every()}
                      onChange={(e) => toggleEnv(n, e.currentTarget.checked)}
                    />
                    <span class="mono wrap-any">{cleanText(n, 63)}</span>
                  </label>
                )}
              </For>
            </Show>
            <label class="row gap-2 flex-nowrap">
              <input type="checkbox" checked={every()} onChange={(e) => setEvery(e.currentTarget.checked)} />
              <span>Every environment, including ones made later</span>
            </label>
          </fieldset>
          <fieldset class="stack">
            <legend class="label">What it may use</legend>
            <label class="row gap-2 flex-nowrap">
              <input type="checkbox" checked={terminal()} onChange={(e) => setTerminal(e.currentTarget.checked)} />{" "}
              <span>Terminals</span>
            </label>
            <label class="row gap-2 flex-nowrap">
              <input type="checkbox" checked={screenOn()} onChange={(e) => setScreenOn(e.currentTarget.checked)} />{" "}
              <span>Screens: look at a desktop or console, use the mouse and keyboard</span>
            </label>
            <label class="row gap-2 flex-nowrap items-start">
              <input
                type="checkbox"
                checked={observeOn()}
                onChange={(e) => setObserveOn(e.currentTarget.checked)}
                class="mt-1"
                aria-describedby="connect-observe-warn"
              />
              <span>
                Observation: read logs, traces and metrics, and what machines use
                <span id="connect-observe-warn" class="hint block" data-testid="observe-warning">
                  It lets the client read what the machines' logs and telemetry hold, which often includes secrets
                  (tokens in addresses, passwords in command lines, other people's data).
                </span>
              </span>
            </label>
          </fieldset>
          <div class="field">
            <label for="connect-expires">Lasts</label>
            <select
              id="connect-expires"
              class="select max-w-56"
              value={expires()}
              onChange={(e) => setExpires(e.currentTarget.value)}
            >
              <For each={TOKEN_LIFETIMES}>
                {(l) => (
                  <option value={l.value} selected={l.value === expires()}>
                    {l.label}
                  </option>
                )}
              </For>
            </select>
          </div>
          <div class="field">
            <label for="connect-label">Name, for the list (optional)</label>
            <input
              id="connect-label"
              class="input max-w-sm"
              value={label()}
              maxlength={TOKEN_NAME_MAX * 2}
              onInput={(e) => setLabel(e.currentTarget.value)}
              autocomplete="off"
              aria-invalid={labelProblem() ? "true" : undefined}
              aria-describedby="connect-label-help"
            />
            <span id="connect-label-help" class="hint">
              The name tells tokens apart in the list below, for example the computer it is for.
            </span>
            <Show when={labelProblem()}>
              {(m) => (
                <span class="field-error" role="alert">
                  {m()}
                </span>
              )}
            </Show>
          </div>
          <Show
            when={!problem()}
            fallback={
              <Notice tone="info" role="status" label="The token command">
                {problem()}
              </Notice>
            }
          >
            <CodeBlock
              title="The command to make the token, to run on the machine that runs the daemon"
              text={tokenCreateCommand(choice())}
            >
              <p class="hint m-0">It prints the token once. Then use it below.</p>
            </CodeBlock>
          </Show>
        </fieldset>
      </Show>

      <Radios
        legend="Which AI client?"
        name="connect-client"
        value={client()}
        onChange={(v) => setClient(v)}
        row
        options={CLIENTS}
      />

      <Show when={st.way() === "http" && usesShell(client(), "http")}>
        <Radios
          legend={client() === "codex" ? "The token is set in" : "The command is run in"}
          name="connect-shell"
          value={shell()}
          onChange={(v) => setShell(v)}
          row
          options={[
            { id: "sh" as const, label: "Linux or macOS (sh, bash, zsh)" },
            { id: "powershell" as const, label: "Windows PowerShell" },
          ]}
        />
      </Show>
      <Show when={st.way() === "http" && client() === "claude-desktop"}>
        <Notice tone="info" label="Claude Desktop">
          Claude Desktop's configuration file starts programs; its documentation does not show it taking a web address
          with a token. Use the first or the second way for it: the program needs no token.
        </Notice>
      </Show>

      <Show
        when={dProblem() && st.way() === "wsl"}
        fallback={
          <For each={files()}>
            {(b) => (
              <CodeBlock title={b.title} text={b.text}>
                {b.note ? <p class="hint m-0">{b.note}</p> : undefined}
              </CodeBlock>
            )}
          </For>
        }
      >
        <Notice tone="info" role="status" label="The command">
          Fix the distribution's name to get the command.
        </Notice>
      </Show>

      <Show when={st.way() !== "http"}>
        <Show when={st.way() === "local"}>
          <p class="hint m-0">
            You must be allowed to use the daemon's socket: be in the group <span class="mono">incus-admin</span>, as
            for <span class="mono">{PROGRAM} up</span>. No token is needed.
          </p>
        </Show>
        <Show when={st.way() === "wsl"}>
          <p class="hint m-0">
            Windows starts <span class="mono">wsl.exe</span>, which starts <span class="mono">{PROGRAM} mcp</span> in
            the distribution and passes standard input and output through. The second <span class="mono">--</span> ends{" "}
            <span class="mono">wsl.exe</span>'s own options. A distribution that nothing uses is stopped by WSL; an open
            connection counts as use. This way has not been tried on Windows yet.
          </p>
        </Show>
      </Show>

      <div class="stack">
        <h3 class="font-semibold m-0">Check that it works</h3>
        <p class="m-0">{CHECKS[client()]}</p>
        <p class="m-0">
          Then ask it, for example: <em>Using {SERVER_NAME}, list my machines and tell me which ones are running.</em>{" "}
          It should call <span class="mono">machines_list</span>. Next:{" "}
          <em>Open a terminal in a running machine and run uname -a.</em> The terminal appears under Terminals below,
          and the machine is marked in the lists.
        </p>
      </div>

      <details>
        <summary class="cursor-pointer font-semibold">What it may and may not do</summary>
        <ul class="m-0 mt-2 pl-5 list-disc stack">
          <li>
            It can list the machines it is allowed to use, open a terminal in one that is running (a stopped machine is
            not started), type, read what the screen shows, and close the terminal. A token with screens can also look
            at a desktop or console, and use its mouse and keyboard.
          </li>
          <li>
            Inside a machine it can do what a shell can do for the machine's normal user, including{" "}
            <span class="mono">sudo</span> where the machine allows it. Give a token only the environments it needs, and
            only the tools it needs.
          </li>
          <li>
            It can't create, start, stop or destroy machines, change an environment, make tokens, or use your own
            terminals in this page. It can't reach an environment its token doesn't name.
          </li>
          <li>
            You watch and end its terminals and screens below. You can take the keyboard from it, and a terminal that is
            idle for 30 minutes is closed.
          </li>
        </ul>
      </details>

      <details>
        <summary class="cursor-pointer font-semibold">If it doesn't work</summary>
        <ul class="m-0 mt-2 pl-5 list-disc stack">
          <Show when={st.way() !== "http"}>
            <li>
              <em>The daemon is not running</em>, or you are refused: start it with{" "}
              <span class="mono">systemctl start weid</span>, and check that you are in the group{" "}
              <span class="mono">incus-admin</span> (log in again after being added).
            </li>
          </Show>
          <Show when={st.way() === "wsl"}>
            <li>
              <em>Nothing shows up:</em> run the command by hand in PowerShell and type{" "}
              <span class="mono">{'{"jsonrpc":"2.0","id":1,"method":"tools/list"}'}</span> and Enter. A reply of one
              line of JSON is the server; anything else on standard output is the cause. If the distribution was
              stopped, the first start takes a moment: run <span class="mono">wsl.exe -d NAME -- true</span> once.
            </li>
          </Show>
          <Show when={st.way() === "http"}>
            <li>
              <em>404</em> on the address: no token exists yet, so the web address does not serve it. Make one.
            </li>
            <li>
              <em>401</em>: the token is wrong, expired or revoked. The reply does not say which; make a new one.
            </li>
            <li>
              <em>403</em>: the address is not one the daemon accepts. Use the address exactly as shown above. Through
              an SSH tunnel on another port, a proxy or a tailnet name, the address has to be in ui.public_urls (or
              added with `weid ui --public-url`).
            </li>
          </Show>
          <For each={clientFailures(client(), st.way())}>{(f) => <li>{f}</li>}</For>
        </ul>
      </details>
    </>
  );
}

/** Says plainly where the web address can be reached from, and how a computer that can't reach it gets there. */
function HttpFacts(p: { loopback: boolean; port: string; url: string; tokensNone: boolean }) {
  return (
    <div class="stack">
      <p class="m-0">
        The address is <span class="mono wrap-any">{p.url}</span>, the one this page was opened at.
        <Show when={p.tokensNone}> No token exists yet, so it answers 404 until one is made.</Show>
      </p>
      <Show
        when={p.loopback}
        fallback={
          <p class="hint m-0">
            The daemon serves it only to requests whose address is its own (127.0.0.1, localhost or [::1], with its
            port) or one of its public URLs (ui.public_urls).
          </p>
        }
      >
        <Notice tone="warn" label="Reach">
          This address works on this computer only: the daemon listens on 127.0.0.1. A client on another computer can't
          reach it, and the port should not be opened to a network you don't trust: a token is a way in to a shell. From
          another computer, make an SSH tunnel with the same port at both ends. A tunnel on another port works once the
          daemon is told its address: list it in ui.public_urls, or run `weid ui --public-url http://localhost:PORT` on
          the daemon's machine.
        </Notice>
        <CodeBlock title="The tunnel, to run on the computer where the client runs" text={tunnelCommand(p.port)}>
          <p class="hint m-0">
            Replace <span class="mono">USER@HOST</span> with your login on the machine that runs the daemon. Leave it
            running, and use the address above on that computer.
          </p>
        </CodeBlock>
      </Show>
    </div>
  );
}
