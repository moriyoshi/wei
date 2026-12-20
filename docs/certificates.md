# HTTPS in a machine: pointing your server at its certificate

A server in a machine (nginx, Caddy, Traefik, a Node or Go program) that is to speak HTTPS to its peers needs a certificate for the
machine's own name. The environment gives one: `wei-agent cert get` makes it, writes the files and keeps them renewed, and your server
reads them. The peers already trust the environment's own authority (the **environment CA**, which the agent puts in the trust
store of every machine of the environment while the `certs` plugin is on, isolated or not), so a `curl https://web.shop.wei.internal` from another machine of the environment works with no `-k` and
no pinning.

This page is for the person who runs the server. How the certificates are made, what the issuer can sign and how a person grants a
machine are in [egress.md](egress.md#certificates-for-the-machines); the command's own reference is in
[guest-agent.md](guest-agent.md#certificates-for-the-machine).

## Before you start

1. The environment's `certs` [plugin](plugins.md) is on (`wei plugin enable certs`).
2. A person has **granted** the machine (`wei certs grant web`). Without a grant `wei-agent cert get` stops and says so. A Vagrantfile can
   only ask for it (`certificates = true` in the provider block); the request waits in `wei certs grants` until someone adopts it. The web UI
   shows it as a card in the tray of requests from machines, and in the environment's Certificates section:

   ![A card in the Requests from machines tray: the machine web of the environment shop, whose Vagrantfile asks for certificates for its own names and api, a line that nothing is granted until you say so with a link to the Certificates section, and the buttons Grant and Decline.](images/web-ui/certs-request-card.png)
3. You are root in the machine, and the machine is a Linux one: a Windows machine's agent refuses `cert`.

The names: the environment's zone is `<environment>.wei.internal`. The machine `web` owns `web.<zone>` and everything under it. Another
name, such as `api.<zone>`, is added to the grant by a person (`wei certs grant web api`); then `wei-agent cert get api` asks for it.
`NAME` in the command is a label (`api` means `api.<zone>`) or a name that ends in the zone, and `--name N` adds more names to the same
certificate.

## Getting the certificate

```sh
wei-agent cert get web --dir /etc/ssl/web --owner www-data --reload 'systemctl reload nginx'
```

It writes these files in the folder (the key first and `cert.pem` last, each put in place with a rename, so a program that reads
`cert.pem` always finds a key that goes with it):

| File | What it is | Mode |
|---|---|---|
| `key.pem` | the private key, made in the machine and never sent anywhere | 0600, owned by `--owner` (root if you give none) |
| `cert.pem` | the certificate | 0644 |
| `chain.pem` | the environment's internal issuer | 0644 |
| `fullchain.pem` | `cert.pem` then `chain.pem`: what a server presents | 0644 |
| `root.pem` | the environment CA's root, public: what a client trusts | 0644 |

- **Where.** The default folder is `/run/wei-agent/certs/NAME`, in memory (the agent's own folder, meant for root), so a reboot starts
  clean and the agent makes the files again when it runs. `--dir` puts them somewhere else: an absolute path of a folder of its own. A
  service that is not root, or that must start at boot before the agent has run, wants `--dir` (under `/etc/ssl`, say) and `--owner`.
- **Who may read the key.** `--owner USER` (a name or a number) gives `key.pem` to that user; the other files are readable by all.
  A server that starts as root and drops privileges after it has read its files (nginx's master process does) can do without `--owner`.
- **Renewal.** A certificate lasts 7 days unless a person set the environment's policy otherwise (1 to 90, `wei certs policy`). The
  agent renews it, with a **new key**, after **two thirds** of its life, and runs `--reload` afterwards (as root, through `sh -c`, 60
  seconds at most, with `WEI_CERT_NAME` and `WEI_CERT_DIR` set). A failed renewal is tried again after 5 minutes; the old certificate
  stays in the files until it ends. The hook does not run after the first `get`: start the server after it, or reload it yourself.
- **Revocation.** A revoked certificate, or one whose grant is gone, has its files removed and the hook is not run. The server keeps
  the old certificate in memory until it is reloaded; a person grants again and `wei-agent cert get` makes a new one.
- **When the environment CA is made again** (`wei certs ca rotate environment`) every certificate it signed is revoked as *rotated*: the agent
  makes a new one at its next look (within 30 seconds), with a new key, and runs `--reload`, so the server needs no action of yours. A machine whose
  grant is gone does not get one. Gossip's certificate is made again as well (the plugin is asked at once).
- `wei-agent cert list` shows what the machine holds and its state; `wei-agent cert rm NAME` removes one and its files.

Write the server's configuration for the folder you gave. In the examples below it is `/etc/ssl/web`, and the zone is
`shop.wei.internal`.

## nginx

```nginx
server {
    listen 443 ssl;
    server_name web.shop.wei.internal;

    ssl_certificate     /etc/ssl/web/fullchain.pem;   # the certificate, then the issuer's
    ssl_certificate_key /etc/ssl/web/key.pem;

    location / {
        proxy_pass http://127.0.0.1:3000;
    }
}
```

nginx reads the files when it loads its configuration, so the hook is `--reload 'systemctl reload nginx'` (or `nginx -s reload`).
`ssl_certificate` wants the server's certificate first and the intermediates after it in one file, which is what `fullchain.pem` is.

## Caddy

```
web.shop.wei.internal {
    tls /etc/ssl/web/fullchain.pem /etc/ssl/web/key.pem
    reverse_proxy 127.0.0.1:3000
}
```

`tls CERT KEY` makes Caddy use these files for the site; it does not manage a certificate for the names a loaded certificate covers
(unless the global option `auto_https ignore_loaded_certs` is set), so it does not go looking for one. If you want to be sure for every
site, put `{ auto_https disable_certs }` at the top of the Caddyfile (this keeps the redirect from HTTP to HTTPS; `auto_https off`
turns the redirect off too). Caddy's Debian package runs it as the user `caddy`, so give that user the key: `--owner caddy`. It reads the files
when the configuration loads, so the hook is `--reload 'systemctl reload caddy'`.

## Traefik

Traefik takes certificates from files only through the **file provider**: `tls.certificates` in its dynamic configuration.

```yaml
# traefik.yml, the static configuration
entryPoints:
  websecure:
    address: ":443"
providers:
  file:
    directory: /etc/traefik/dynamic
    watch: true
```

```yaml
# /etc/traefik/dynamic/web.yml
tls:
  certificates:
    - certFile: /etc/ssl/web/fullchain.pem
      keyFile: /etc/ssl/web/key.pem

http:
  routers:
    web:
      rule: Host(`web.shop.wei.internal`)
      entryPoints: [websecure]
      service: web
      tls: {}
  services:
    web:
      loadBalancer:
        servers:
          - url: http://127.0.0.1:3000
```

Traefik's page says the file provider watches the dynamic configuration for changes; it does not say that a certificate file rewritten
under an unchanged configuration is read again. So the safe hook is `--reload 'systemctl restart traefik'`. Give the key to the user
Traefik runs as (`--owner traefik`, if it does not run as root).

## Node.js

A server:

```js
const fs = require("node:fs");
const https = require("node:https");

const dir = "/etc/ssl/web";
const options = () => ({
  key: fs.readFileSync(`${dir}/key.pem`),
  cert: fs.readFileSync(`${dir}/fullchain.pem`),
});

const server = https
  .createServer(options(), (req, res) => res.end("hello\n"))
  .listen(8443);

// Take the renewed certificate without a restart. The agent puts files in place with a rename, so watch the folder, not a file.
let timer;
fs.watch(dir, { persistent: false }, () => {
  clearTimeout(timer);
  timer = setTimeout(() => {
    try {
      server.setSecureContext(options()); // new connections only
    } catch (err) {
      // The files are written one after the other, so a key can show up before its certificate: the last event brings the pair.
      console.error("certificate not reloaded:", err.message);
    }
  }, 500);
});
```

Without the `fs.watch` part, give the hook a way to restart the program: `--reload 'systemctl restart myapp'`.

A Node **client** that calls another machine over HTTPS must trust the environment's root, and Node does not use the system's trust store.
The agent has this in hand: in a machine that has the environment CA installed (as it is whenever the `certs` plugin is on), it sets `NODE_EXTRA_CA_CERTS` for login shells, in `/etc/profile.d/wei-egress-ca.sh` and `/etc/environment`,
unless the variable is already set ([egress.md](egress.md#looking-inside-https) lists what is covered). A **systemd service** does not
read those files: put the variable in its unit, pointing at the root that `cert get` wrote:

```ini
[Service]
Environment=NODE_EXTRA_CA_CERTS=/etc/ssl/web/root.pem
```

Node reads the variable when it starts, so a program must be restarted to change it. The root changes only when a person rotates the environment CA.

## Go

`tls.LoadX509KeyPair` reads a pair once. To follow the renewals, give the server a `GetCertificate` that loads the pair again when the
files change. The agent writes `cert.pem` last, so a new modification time of `cert.pem` means the rest of the pair is already there:

```go
package main

import (
	"crypto/tls"
	"net/http"
	"os"
	"sync"
	"time"
)

type keypair struct {
	dir  string
	mu   sync.Mutex
	mod  time.Time
	cert *tls.Certificate
}

func (k *keypair) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	fi, err := os.Stat(k.dir + "/cert.pem")
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cert == nil || !fi.ModTime().Equal(k.mod) {
		c, err := tls.LoadX509KeyPair(k.dir+"/fullchain.pem", k.dir+"/key.pem")
		if err != nil {
			if k.cert != nil {
				return k.cert, nil // keep serving the one that works
			}
			return nil, err
		}
		k.cert, k.mod = &c, fi.ModTime()
	}
	return k.cert, nil
}

func main() {
	kp := &keypair{dir: "/etc/ssl/web"}
	srv := &http.Server{
		Addr:      ":8443",
		Handler:   http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hello\n")) }),
		TLSConfig: &tls.Config{GetCertificate: kp.get},
	}
	panic(srv.ListenAndServeTLS("", "")) // the names are empty: the certificate comes from GetCertificate
}
```

`LoadX509KeyPair` accepts a file with the certificate followed by its issuer, which is `fullchain.pem`. A Go **client** uses the system's
trust store, which holds the environment's root, so it needs nothing; to trust the root alone, add `root.pem` to an `x509.CertPool` of
your own. A program that serves a plain `tls.Config{Certificates: ...}` and does not reload has to be restarted by the hook instead.

## Why there is no ACME

The environment does not offer ACME, and you do not need it here. The names are in a zone that exists only inside the environment
(`*.wei.internal`), so no public authority will issue for them, and nobody outside the environment should want a certificate for them.
The environment's own issuer is limited to that zone and the peers' network, and the peers already trust its root. The challenge
that ACME makes you pass (a record in public DNS, or a reachable port 80) has no meaning for such a name, and the machine makes its key
itself and asks through the guest agent instead. A service that must be reached from the public internet needs a publicly trusted
certificate, which is not what this gives; it belongs to whatever stands in front of that service (Tailscale Funnel, which makes
a machine's service public and gets its certificate from the tailnet: [tailscale.md](tailscale.md#funnel)).

The zone is for the machines only. The environment CA that vouches for it can sign **nothing outside the zone and the peers' range** (the
root carries the constraint and the plugin refuses to issue anything else), so trusting it where a program honours the constraint trusts no
more than the zone; the root can be downloaded (`wei certs ca --environment --pem`, or the Certificates section) for a machine that is not
isolated or a program with its own list of authorities. Not every client applies a root's constraints (see [egress.md](egress.md#the-two-authorities)
for which were checked): do not trust it in a browser of the host, where the zone's names are not reachable anyway. From the host, reach a
machine's service through a forwarded port instead.

## When the certificate manager is down

The machine's files are in the machine: a certificate it holds keeps working while the plugin is stopped, starting or failed, whatever
the plugin's state, and the agent retries a renewal that could not be made after five minutes. The plugin is needed to *get* a new
certificate or to renew one; an agent that asks while it is down is told so and tries again. (HTTPS *inspection*, which also runs on the
plugin, is a different matter: it keeps carrying the names it already has a certificate for, for what is left of their day, and refuses the
rest; [egress.md](egress.md#when-the-certificate-manager-is-not-running) has the details and the opt-out.)

## For an AI agent: the MCP tools

An AI agent in a machine can ask the certificate manager how things stand, through the machine's [introspection](introspection.md) endpoint. It can look and nothing
else: it can't make, hand out or revoke a certificate, grant a name, or change what the environment trusts. A person grants the tools like any other, and the `certs`
plugin has to be on in the environment (a tool says so when it is not).

| Tool | Group | What it says |
| --- | --- | --- |
| `certs_status` | `certs` | The environment's zone, the environment CA that the machines trust (fingerprint, subject, validity) and the issuers under it (the inspection CA is shown as a second root), the lifetime a certificate gets, how many certificates are live and revoked, how many machines have a grant, and how many upstream authorities and pinned keys a person set (counts only). With `machine`: that machine's own name in the zone, the names its grant adds and how many certificates it holds. |
| `certs_list` | `certs` | The machines' own certificates that are live or ended in the last day, newest first: serial number, machine, names, validity, live, revoked or ended, and how it was asked for (`agent`, `person` or `service`). Takes `machine` and `limit` (at most 200). |
| `certs_trust_coverage` | `certs-coverage` | Which programs in the machine trust the environment CA's root (the system's store, Node.js, Python's `requests`, Java, Git, curl, Firefox, programs that pin a key), covered, not covered or unknown, with the machine's own agent's words, and whether the machine's trust store has the environment CA's present root. |

`certs` can be granted up to the whole environment. `certs-coverage` can be granted **for the machine itself only**, although it only reads: its answer is the machine's own
agent's account of itself, in its own words, and another machine's would be a stranger's text in this agent's context. An agent that is granted it has its own machine's
report and no other's, whatever it asks for.

What an agent never sees, whatever it is granted: a private key (not even the one a person's `wei certs issue` showed once); a certificate or a request in PEM; the
issuance log, because its inspection lines name the sites that machines visited; the authorities and keys a person trusts for upstream servers, because they name a
company's hosts; the client certificates the host holds for inspected connections; who revoked a certificate and why. It sees fingerprints, serial numbers, the machines'
own names and dates. The tools' descriptions tell the model that the trust report is untrusted data.

The names that would change something (`certs_issue`, `certs_import`, `certs_revoke`, `certs_grant`, `certs_trust_add` and the like) can never be granted: they are on the
[list of what can never be granted](introspection.md#what-can-never-be-granted). Getting a certificate is still the machine's own `wei-agent cert get`, which needs a grant by a person.

## Checking it

```sh
wei-agent cert list                                   # in the machine: the name, the serial, the end, the state
openssl x509 -in /etc/ssl/web/cert.pem -noout -subject -enddate -ext subjectAltName
curl --cacert /etc/ssl/web/root.pem https://web.shop.wei.internal:8443/   # from a peer, if it has the file; the system store works too
```

`wei certs list` on the host shows the live certificates of the environment, and `wei certs issued --kind internal` what the plugin
made (never a key). The Certificates section of the environment's page and the machine's Certificates card show the same.
