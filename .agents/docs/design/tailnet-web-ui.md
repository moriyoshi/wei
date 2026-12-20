# The web UI on the tailnet, and a Tailnet page (plan)

Asked for on 2026-12-18. Status: **plan, nothing is built.** It needs the Tailscale branch
([tailscale.md](tailscale.md), full membership) merged, and `ui.public_urls` with its dynamic, expiring,
origin-bound entries (being built in the main tree). Build both parts after the Tailscale merge.

## 1. Browsing the web UI through the tailnet

Today every tailnet device the product makes is a **machine**. The UI needs a device for the **host**.

- **A host device**, made by `wei-tailscale` beside the machines' devices, only when it is switched on
  (`tailnet.web_ui: true`, off by default). Its name is the host's name plus `-provision`, and it can be changed. Its state
  is kept like a machine device's state, so the name stays the same after a restart.
- **What it serves**: only the web UI, and `/mcp` when that is switched on (see "Decided"), passed through to the loopback
  listener. It serves nothing else: no SSH and no other ports.
  - HTTPS on 443 with the tailnet's certificate (`ListenTLS`; this needs HTTPS switched on for the tailnet).
  - When that is refused, plain HTTP on 80 inside the tailnet, with the refusal's message on the Tailnet page.
- **Allowing the address**: the program adds its own address (`https://<name>.<tailnet>.ts.net`) as a **dynamic public
  URL**. It renews the entry while the device is up and lets it expire when the device goes down. So the Host, Origin
  and origin-bound token rules of `ui.public_urls` apply unchanged, and there is no second set of checks.
- **Who may open it** (the tailnet gates the port; we decide who gets in):
  1. The peer's identity comes from `LocalClient().WhoIs`, never from a header. Only users listed in
     `tailnet.web_ui_users` are allowed (empty: nobody, so switching it on alone opens nothing). Tagged devices are
     refused unless listed by tag.
  2. Then the usual login: `weid ui --public-url https://<name>…` (or the Tailnet page's button, from a
     session that is already logged in) gives a link that works once, on that origin only. No new kind of
     credential is added. Signing in by tailnet identity alone would be a second way in, and it is not planned.
- **Funnel never**: the UI is root-equivalent, so it is never served on the public internet. A test makes sure the host
  device has no Funnel entry.
  (2026-12-27: the host device is not built yet, so there is no such test to write. Funnel as built takes a machine of an
  environment and nothing else: its routes, its keys in `tailnet.json` and its narrow-policy entries are all per machine, and the host
  program has no rule for a device of its own. When the host device is built, its test must fail on any Funnel entry for it; keep
  that test with the device.)
- **Proxy rules**: the program passes on the request with its own Host and Origin unchanged. It adds no
  `X-Forwarded-*` header that the daemon would believe. It strips hop-by-hop headers, carries WebSockets
  (terminals, screens), and limits connections per peer.
- **Logs**: each peer that connects is logged with its login name and node, and each refusal with its reason. Tokens
  are never logged.

## 2. The Tailnet page

A sidebar entry **Tailnet** (shown when the package is installed):

- **State**: connected or not, the tailnet's name, and a sign-in link when one is needed (the only place it shows apart
  from the log). Whether an auth key is set (never the key), and the tailnet's own warnings shown as they are
  (HTTPS not enabled, Funnel not allowed).
- **The host device**: on or off, its address, the allowed users, and the dynamic URL's expiry. A button gives a
  login link for it.
- **Members**: every machine that is a device, across environments: its tailnet name, its address, online or not,
  SSH and its users, enabled ports, and Funnel with its public address.
- **Refusals**: the latest ones (user not allowed, port not enabled, machine stopped), from the program's log.
- On each machine's Overview, a **Tailnet** section has the same switches as `wei tailnet enable` and
  shows the machine's own line from the list above.
- While anything is public through Funnel, every page shows a notice saying so (built with Funnel, 2026-12-27: `PublicBanner`).

### What was built (2026-12-19), and what was left out

Built, from the API as it is: a sidebar **Tailnet** page (`web/src/pages/Tailnet.tsx`: host program connected or not, the
tailnet's name, `auth_key_set` with Set, Replace and Remove, what `problems` says, and every member with its device name
(`assigned`, with `node` when it differs), state, message, addresses and settings, with Settings and Take off) and a
**Tailnet** section in each machine's Overview (`pages/machine/TailnetSection.tsx`: the same switches as
`tailnet enable`, in a dialog). The overview is fed by the `tailnet` event (`api/state.ts`), the request only fills the
first paint. The key dialog (`components/Tailnet.tsx`) has one password field (`autocomplete=off`), empties it before the
request goes out, shows only the daemon's field message, and is off on a page that came over plain `http://` from another
address (the daemon refuses it too). The mock is `web/mock/tailnet.mjs`.

Left out because the API does not have it, so the page does not pretend: the sign-in link (nothing signs in
interactively; machines join with an auth key), the SSH users (a session is the machine's one normal user, no list exists),
the enabled ports and Funnel (planned only), the refusals list, the host device and the expiry of a dynamic URL (part 1 is
not built), and the tailnet's own warnings (HTTPS, Funnel). They come with the API that carries them.

## Tests

- **Simulated tailnet (testcontrol)**:
  - an allowed user loads the UI over HTTPS (or HTTP), logs in with a link for that origin, and opens a terminal and
    a screen over WebSockets;
  - an unlisted user and a tagged device are refused before any page;
  - a token from the loopback link is refused on the tailnet address, and the other way round;
  - when the device goes down, the URL expires and the sessions end.
- **Browser tests**: the page with the mock (states, sign-in link, Funnel notice).
- **Last**: one run against the real Tailscale service, with the test auth key planned in TODO.md.

## Decided (2026-12-18)

- **The host device serves the web UI only.** The host's SSH is not something the product manages, so it never
  carries SSH, and the machines keep their own devices.
- **`/mcp` may be reachable over the tailnet.** It is off by default (`tailnet.mcp: true` switches it on) and has its own
  allow list (`tailnet.mcp_users`). The bearer token is still required, and a token is bound to the origin it was issued
  for, so a token from the loopback address doesn't work over the tailnet. `wei mcp` (and the AI clients
  section of the landing page) give the tailnet address and the token command for a client on another device.
  Like the UI, it is never served through Funnel.
