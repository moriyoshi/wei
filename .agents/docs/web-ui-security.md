# The web listener's request rules

Code: `internal/webui/server.go` (`serve`, `resolve`, `csp`), `origins.go` (public URLs), `auth.go`
(logins, sessions, tickets), `internal/config/publicurl.go` (the syntax), `internal/rest/provision/util.go` (`wsOptions`).

1. **Host.** A loopback name (`127.0.0.1`, `localhost`, `[::1]`) with the listener's port, or the host[:port] of a public
   URL (`ui.public_urls`, or one added through `/public-urls`). Anything else is 403 with `default-src 'none'`. This is
   the DNS-rebinding defence; it is an allowlist of names the operator wrote, never a pattern.
2. **Origin**, if present: for loopback `http://`+Host; for a public URL exactly its origin. Terminal and screen
   WebSockets need one.
3. **The origin key** (`LoopbackOrigin` or `scheme://host[:port]`) goes into the request context
   (`provision.WithOrigin`). Login tokens, sessions and terminal tickets carry it and are accepted only with the same one.
   A login used at the wrong origin is burned.
4. **WebSocket upgrades** pass the recorded origin as `OriginPatterns` (`wsOptions`), because the library compares the
   host of the Origin with `r.Host` and ignores the scheme and a default port.
5. **Never believed:** `X-Forwarded-*`, `Forwarded`. Cookies are not used. They are logged and shown on the refusal page, as what
   the client claimed, for diagnosis only.
6. **Expiry** of a run-time URL: `Origins.Sweep` (every request, and a ticker in `Server.Serve`) -> `Auth.EndOrigin`
   (sessions end through `onEnd`, so screens close) and cancellation of the live requests of that origin.
7. `/mcp` is on the same listener: rules 1 and 2 apply, then the bearer token. The MCP SDK's own localhost check is off
   (`DisableLocalhostProtection`) because it would refuse every public Host.
8. `/login-links` and `/public-urls` are answered 403 on this listener; they exist on the Unix socket only.

9. **Export tokens** (`Auth.IssueExportToken`/`ConsumeExportToken`, `Server.checkExportToken`; 2026-12-26). A volume's export is the
   one place where a link, not a `fetch`, carries the request: a link can't send the session header, and a `fetch` would hold
   the archive in the page. `POST .../volumes/V/:export-token` (a person; Web listener only; the volume is looked at first) answers
   a 256-bit token, kept as a hash, 60 s, single use, bound to one environment and volume, at most 64 (the oldest is dropped).
   `GET .../export?token=` takes the place of the bearer check for that route only: the token is spent first (a wrong volume burns
   it, as a ticket does), the `token` is taken out of the query before the handler, and nothing logs a query (the refusal log has the
   path only; `TestAnExportTokenIsNotLoggedOrPassedOn`). Rules 1 and 2 still apply, a request that `Sec-Fetch-Site` says another site
   started is refused without spending the token, and the handler's person-only rule (`insecure_origin`) runs as for the bearer path.
   The token is not bound to the origin it was asked at, unlike a ticket: a followed link carries no `Origin` and no declared
   origin, so behind a Host-rewriting tunnel it looks like a loopback request, and a binding would refuse every download there; the
   token ends with its origin (`EndOrigin`) all the same. The response says `Cache-Control: no-store` and `Referrer-Policy:
   no-referrer`.

Tests: `internal/webui/public_urls_test.go` (matrix, binding, CSP, MCP, expiry with a fake clock),
`internal/config/publicurl_test.go`, `internal/uicmd/public_urls_test.go`, and `web/e2e-daemon/daemon.spec.ts`
(a TCP forwarder in `web/scripts/e2e-daemon.mjs` plays `ssh -L`; the daemon's config lists it).

## Tunnels and identity-aware proxies

**What was wrong with a dev tunnel (found 2026-12-18).** The login POST at `https://NAME-8460.REGION.devtunnels.ms` got 401. The
response headers the user pasted (`server: Kestrel`, `www-authenticate: tunnel`, `x-served-by: tunnels-prod-rel-...`, no body,
no CSP) were the relay's, not ours: a private tunnel authenticates the browser with a cookie of its own, page navigations carry
it, and the web client's `fetch` used `credentials: "omit"`, so the relay refused every API call. Our daemon accepted the tunnel's
Host and Origin (checked against the installed daemon). So: `session.credentialsFor` sends same-origin cookies on any
non-loopback name and none on loopback (where browsers share cookies between ports, e.g. a guest's forwarded port).

**Cookies.** The daemon sets none and reads none; a cookie a proxy set passes through and is ignored. Cookie headers are never
logged (the refusal log lists the headers it names, nothing else).

**Token header.** IAPs read `Authorization` as their credential. Off loopback the client sends the token in
`X-Wei-Token` (`provision.TokenHeader`; `BearerToken` prefers it to `Authorization`, because a proxy may add its
own). Loopback keeps `Authorization`. `/mcp` copies the header into `Authorization` for the MCP layer (webui/server.go), so an AI
client can put its token there when the proxy owns `Authorization`. The header is a custom header: a page of another site needs a
preflight to send it, which is always refused (`TestPreflightIsNeverAnswered`). Never logged.

**Identity headers** (`X-Goog-Authenticated-User-Email`, `X-Goog-Iap-Jwt-Assertion`, `Cf-Access-*`, `X-Forwarded-User`...) are
not read at all (`TestTokenHeaderForIdentityAwareProxies`). Future: log in with a verified proxy JWT (TODO.md).

**Telling the proxy's answers from ours** (client). The daemon's errors are JSON with `type: "error"`. A 401/403 without it, or
a redirect (`redirect: "manual"`: `opaqueredirect`), is the proxy's: sign-in page `proxy-refused` (with its `WWW-Authenticate`) or
`proxy-signin`, and the stored session is kept (the daemon did not end it). Streams do the same through `handleStatus`; a WebSocket
that a proxy refuses shows nothing of why (browsers hide it), but the event stream is always open and says it.

**Proxies that rewrite Host (the dev tunnel default).** Microsoft: the relay "will rewrite the http host header to be localhost"
(https://learn.microsoft.com/en-us/azure/developer/dev-tunnels/troubleshooting; `devtunnel update --host-header unchanged` turns it
off, which VS Code's port forwarding doesn't offer). Origin is not documented; the rule assumes it is kept. So the daemon sees
`Host: localhost[:PORT]` (maybe without the port), the browser's `Origin: https://NAME.devtunnels.ms` on POSTs and WebSockets, and
no Origin on a same-origin GET. `effectiveOrigin` (server.go):

1. Host of a listed public URL: as always (Origin, and the declared origin, must be exactly its origin).
2. Host a loopback name with our port (or with no port, while any public URL is listed): the claim is the Origin if there is one,
   else the page's declared origin, `X-Wei-Origin` (`OriginHeader`; the web client sends `location.origin` with every
   call: `session.originHeader`). Origin and declared origin must agree when both are there. No claim, or `http://`+Host: the
   loopback origin, as ever. A claim that is exactly the origin of a listed entry **whose host is not a loopback name**: that entry's
   origin (key, CSP, WebSocket `OriginPatterns`, token binding and expiry follow). Anything else: `origin_not_allowed`.
3. WebSockets send no custom header, but the browser sends the page's Origin on them, so rule 2 uses that.

Why this is safe, by who can send what:
- **A page of another site in the user's browser** can't forge `Origin` (the browser sets it, and it is the page's own, refused). It
  can't send the custom header without a preflight, and the daemon answers every preflight with a refusal and no `Access-Control-*`
  (`TestPreflightIsNeverAnswered`). Through DNS rebinding its Host is the attacker's name: rule 1 of the listener refuses it.
- **A non-browser process on this computer** can send any Host and header, and already reaches the port; tokens are bound to the
  effective origin, a public origin's login link is minted only on the socket, so declaring an origin gains nothing without its token.
- **The declared origin must be in the allow list**, and an entry whose host is a loopback name (`http://localhost:9000`, an `ssh -L`
  forward) is never accepted through a loopback Host: a page there can be any program on this computer (a guest's forwarded
  port), so its token would otherwise work against the daemon directly.
- A tunnel in front of a public listener is not weaker: the tunnel is the only thing that can set the Host.
- The CSP of a page served under a loopback Host names `ws://` of that Host and relies on `'self'` for the public `ws(s)://`
  (current browsers do).
Tests: `TestTunnelThatRewritesHostToLoopback` (login, GET, SSE, terminal, refusals; three Host spellings), the rows of
`TestHostAndOriginWithPublicURLs`, `web/tests/session.test.ts`, and the browser tests "behind a tunnel that rewrites Host" in
`web/e2e-daemon/daemon.spec.ts` (`proxy(..., rewriteHost)` in `web/scripts/e2e-daemon.mjs`, with and without its own cookie).

## Diagnostics

Every refusal has a code (`api.ErrorMetadata.Code`, in openapi): `host_not_allowed`, `origin_not_allowed` (403),
`token_origin_mismatch`, `login_expired`, `login_used`, `login_unknown` (401; the daemon keeps the hash of a spent or expired login for
15 minutes, to tell which; links live 60 s, as before; the 401 is logged as `login refused` with the Host and Origin the request had). `Server.refuse` logs it once a minute per (rule, Host, Origin) at
Warn (`web UI request refused`: rule, why, host, origin, x_forwarded_*, forwarded, path without query, the accepted
origins, the fix); never a token, query or Authorization header. A refused page load gets a small HTML page (no script, no
style, CSP `default-src 'none'`) that shows the Host and the proxy's claim, escaped, and does not list the accepted
addresses (anyone who can reach the port would learn the configuration; the log has them). The sign-in page
(`LoginScreen`) maps the codes to messages and shows `location.origin` and the server's message. A proxy's own error page is
told from the daemon's: no JSON body means "the server answered N".

Tests: `internal/webui/proxy_test.go` (codes, log without secrets, HTML page, token header, identity headers, preflight),
`web/tests/session.test.ts` and `client.test.ts` (credentials, token header, redirects, proxy answers), `web/tests/pages.test.tsx`,
`web/e2e/login.spec.ts` (mock), and `web/e2e-daemon/daemon.spec.ts` (behind a private tunnel and an identity-aware proxy: `proxy()`
in `web/scripts/e2e-daemon.mjs` keeps Host and Origin, wants its own cookie, answers 401 or 302 without it, refuses an unknown
Authorization; terminal, screen, expiry of the proxy's sign-in).

## The guests' endpoint for agent updates (not the web listener)

A second listener exists, on by default (`agent.update_over_network`), and it faces guests, who are untrusted. Rules:

1. **Where.** `gateway:8470` of each Incus network that this daemon made (`machine.IsOurBridge`, or the bootstrap marker
   `user.wei.bootstrap`); never `0.0.0.0`, never the loopback address, never a network of anybody else. The set is
   read from Incus every 30 s and the listeners follow it (`agentupdate.Service.Sync`; tests listen on 127.0.0.x to show a
   foreign bridge is not bound).
2. **What.** GET of `/agent-update/v1/manifest.json`, `manifest.sig` and `files/<name>` where the manifest lists `<name>`: the
   agent programs the daemon carries (not secret) and their signed manifest. Everything else is 404, other methods 405. Nothing
   from a request is used for anything else: no path, header, address or body reaches a file name, a command or Incus.
3. **How much.** 30 manifest requests and 4 program downloads a minute per guest address, 4 downloads at once.
4. **No firewall rule.** None is created, so none can be left behind or touch a rule that is not ours. If the host's firewall
   drops input from the bridge, guests simply cannot reach it.
5. **Trust.** The agent does not trust the network: it checks an ed25519 signature with the key built into it at `make agent`,
   then size and hash, and refuses an earlier serial. A guest that spoofs the gateway can only offer what the key did not sign,
   which is refused. See [agent-updates.md](agent-updates.md).
6. **Off.** `agent.update_over_network: false` closes the listeners. `GET /server` `agent_updates` shows the state.
