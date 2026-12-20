# Making a plugin package

This page is for people who make a [third-party plugin](plugins.md#third-party-plugins): a file, `NAME-VERSION.weiplugin`, that someone installs with
`wei plugin install` or the web UI's **Add plugin...**. What a person sees when they install one, and what the daemon guarantees about it, is in
[plugins.md](plugins.md). Here is what you put in the package, what your program finds when it runs, and what the daemon refuses.

A plugin is a **service of one environment**: a program in a container of its own, with **no network card**, that keeps its data in a
[volume](volumes.md) of the environment and answers HTTP (or a byte stream) through the daemon. The machines of the environment, people and the daemon call it;
it calls nobody but the daemon. You supply the program and the root file system it runs in. The daemon supplies the init, the guest agent, the account it
runs as, the limits and the sandbox.

## What is in a package

A package is a tar file (gzip is allowed), usually named `NAME-VERSION.weiplugin`:

```
hello-0.1.0.weiplugin
  plugin.yaml            the manifest (YAML or JSON)
  images/amd64.tar.gz    the container image for amd64, as an Incus unified image: rootfs/ and, optionally, metadata.yaml
  images/arm64.tar.gz    the same for arm64 (an image for each architecture the package supports; `wei plugin pack` writes one)
  README                 optional: plain text (README, README.md or README.txt)
  skills/NAME/SKILL.md   optional: a skill for the coding agents of the machines, and plain text files beside it (see Skills)
  plugin.sig             optional: the signature of the other files (see Signing a package)
```

Nothing else may be in it: no links, no folders but `images/` and `skills/`, at most 64 entries (the skills' have a limit of their own). `plugin.sig` is the one optional file that is not yours to write by hand: it is a signature ([Signing a package](#signing-a-package)).
The limits, which the daemon's administrator can lower or raise ([settings](configuration.md#third-party-plugins)):

| What | Limit |
|---|---|
| the package | 1 GiB (`plugins.third_party.max_package_mib`) |
| `plugin.yaml` | 256 KiB |
| the README | 64 KiB, shown as text and never as markup |
| an image unpacked | 2 GiB (`max_image_mib`) and 200000 entries (`max_image_entries`) |

The package must have an image for the architecture of the computer it is installed on, or it is refused (`bundle_invalid`, naming `/images`).
Write programs that run as they are: a statically linked executable is the simplest root file system there is, and the one this page uses. Anything your program needs
(a shell, a CA bundle, a library) is in the image, because nothing is added to it but what is listed under
[What the daemon does to the image](#what-the-daemon-does-to-the-image).

## The manifest

`plugin.yaml` is read as data from a stranger. It is YAML or JSON, one document; **a field it does not know is refused, naming it**, and so is a field a third party
may not say ([What the daemon refuses](#what-the-daemon-refuses)). Text in it (title, description, publisher) is shown to a person as text, in a frame that says you wrote
it; it may not hold control or direction-changing characters.

```yaml
schema: 1
name: hello
version: 0.1.0
publisher: {name: Example Ltd, url: "https://example.com"}
title: Hello
description: Answers a greeting to the machines and the people of an environment.
command: [/opt/hello/hello]
port: 8080
resources: {memory_mib: 64, cpus: 1, processes: 32}
volumes:
  - {name: data, path: /var/lib/hello, quota_bytes: 16777216}
endpoints:
  - {name: hello, kind: http, callers: [machine, person], methods: [GET], path: /v1/hello, listener: {kind: socket}}
  - {name: health, kind: http, callers: [daemon, person], methods: [GET], path: /v1/health, listener: {kind: socket}}
callbacks: []
permissions: [serves-machines:hello, volume:data]
health: health
```

| Field | What it says | Rules |
|---|---|---|
| `schema` | The manifest's format. | `1`. |
| `name` | The name you suggest. The person installing may give another (`--as`). | A name as described in [Names](#names). |
| `version` | Your version. | Semantic: `1.2.3`, with an optional `-pre` and `+build`. Write it so that YAML reads it as text (`0.1.0` does; `1` or `1.2` is a number and is refused). |
| `publisher.name` | Who made it. **A claim**: the person is told so, and nothing checks it. | Required, one line, at most 60 characters. |
| `publisher.url` | Your address, shown as text and never a link. | Optional, `https`, at most 200 characters. |
| `title` | A short name for the review and the card. | One line, at most 80 characters. |
| `description` | What it does. | At most 1000 characters. |
| `images` | `amd64` and `arm64`: `{file: images/ARCH.tar.gz, sha256: HEX}`. `wei plugin pack` fills it in. | `file` is that path; `sha256` is the digest of the image file, in lower-case hexadecimal. A digest that is not the image's is refused. |
| `command` | The program: a list, the first word an absolute path **inside the image**. | Each word at most 256 characters. There is no shell and no `PATH`: write full paths. |
| `port` | The port of your HTTP server, on the loopback of your container. | 1024 to 65535. Needed when any endpoint is `http`, and refused when none is. |
| `resources` | `memory_mib`, `cpus`, `processes`. | Memory 16 up to `max_memory_mib` (default 1024; 256 when absent), CPUs 1 up to `max_cpus` (default 2; 1 when absent), processes 8 to 512 (128 when absent). Threads count as processes: a program with a runtime that starts many needs room. |
| `volumes` | Where your data is kept. | At most 2. See [Volumes](#volumes). |
| `endpoints` | What it answers. | At most 24, of which at most 8 are open to machines. See [Endpoints](#endpoints). |
| `callbacks` | What it may ask of the daemon. | Only `machines.list`, or none. |
| `permissions` | The list of what the rest of the manifest uses, one id each. | **Exactly** what is derived from the rest (below), no more and no less. |
| `health` | The name of an endpoint that answers the daemon's health probe. | Required. See [Health](#health). |
| `settings` | What a person may set without a new package. | Optional, at most 16. See [Settings](#settings). |
| `skills` | The names of the skill folders of the package (`skills/NAME/`). | Optional, at most 8. See [Skills](#skills). |

**Permissions** are derived from the other fields, and you list them so that you and the reader both see the list. The ids are `volume:NAME` for each volume,
`callback:machines.list` for the callback, and `serves-machines:ENDPOINT` for each endpoint that lists `machine` as a caller. A manifest whose list has one that nothing
uses, or lacks one that something uses, is refused naming it (`permission_refused` for a permission outside the allowed set, `bundle_invalid` otherwise). The person reads
the list in words that the daemon makes, not yours.

### Settings

`settings` is a list of values that the person who runs your plugin may choose, each with a type and bounds that the daemon holds them to. You never parse or check a value that the daemon has not already checked
against what you declared, and a person gets a form for them in the web UI and `wei plugin settings` on the command line.

```yaml
settings:
  - {name: workers, title: Parallel dumps, description: How many databases are dumped at once., type: int, default: 4, min: 1, max: 16}
  - {name: schedule, type: enum, default: nightly, values: [hourly, nightly, weekly]}
  - {name: prefix, type: string, default: dump, max_length: 32}
  - {name: compress, type: bool, default: true}
```

| Field | Rules |
|---|---|
| `name` | Like a plugin's name without the length rule: lower-case letters, digits and hyphens, a letter first, at most 24 characters; each once. |
| `type` | `string`, `int`, `bool` or `enum`; nothing else. |
| `default` | Required, and a value of the setting itself (an int in its bounds, an enum's value). YAML may write it as a number or a boolean; it is kept as text. |
| `max_length` | For `string`, required, 1 to 1024. A string is any text of at most that many characters, with no control characters. |
| `min`, `max` | For `int`, both required, each within plus or minus 2^53, `min` not above `max`. |
| `values` | For `enum`, required: 2 to 32 values, each at most 64 characters with no space or control character, each once. |
| `title`, `description` | Optional; 60 and 200 characters. Shown as text. |

A bound that belongs to another type is refused (`min` on a `bool`), as is any field that is not in the table; the refusal names it (`/settings/0/min`). More than 16 settings are refused.

**Your program reads them from its environment**, as `WEI_SETTING_NAME`: the name in capitals with hyphens as underscores (`workers` is `WEI_SETTING_WORKERS`, `max-conns` is `WEI_SETTING_MAX_CONNS`), always set, to
the person's value or to your default. They are read when the program starts: when a person changes a setting the daemon starts your program again. A value is checked by the daemon before it reaches you, but it is still a
person's text: use it as data, never as a path or a command without your own check.

The settings are part of the manifest, so adding or changing one is a change that a person sees in the diff of an update, and **declaring a setting differently** (smaller bounds, another type) drops the values that no longer fit (the default applies and the change log says so).

### Volumes

```yaml
volumes:
  - {name: data, path: /var/lib/hello, quota_bytes: 16777216}
```

A volume is a volume of the environment that no machine has. It is made when the plugin is first turned on, stays when machines are destroyed and when the plugin is turned off, and is deleted
with the environment or when the person says so. `name` is 1 to 24 lower-case letters, digits and single hyphens, a letter first; the volume is `wei-plugin-NAME` in the environment's list
for the volume called `data`, and `wei-plugin-NAME-VOLUME` for another. `path` is a clean absolute path in your container, and **not** under `/proc`, `/sys`, `/dev`, `/run`, `/etc`, `/bin`, `/sbin`, `/usr`, `/lib`, `/boot`,
`/tmp`, `/var/tmp`, `/root` or `/var/lib/wei-agent`. `quota_bytes` is at least 1 MiB and at most `plugins.third_party.max_volume_mib` (default 1 GiB). The quota is asked of Incus; **a storage pool of type `dir` does not enforce it**, and the person is told so
at the review and may be refused the install by policy (`pool_without_quotas`). On such a pool the limit is **soft**: the daemon counts what your volume and your root disk hold, now and then, and
**stops your plugin** (state `error`, "over its disk limit", your data kept) when a count finds one of them over its limit. Between two counts you can write more than the quota, so do not
depend on a write failing at it, and do not write up to it: leave room, and clean up what you can. Your root disk (512 MiB) counts the image too. The count follows no link and enters no mount, and counts a file with several links once; it
can't see a file you deleted while you still hold it open. [The soft disk limit](plugins.md#the-soft-disk-limit) says how it works.

The first volume's path is in the environment of your program, as `WEI_PLUGIN_DATA`. The folder belongs to your account and is mode 0700.

### Endpoints

An endpoint is one thing that callers may do. `callers` is a list of `machine`, `person` and `daemon` (not `mcp`: [What the daemon refuses](#what-the-daemon-refuses)).

| Field | Meaning |
|---|---|
| `name` | 1 to 24 lower-case letters, digits and single hyphens, a letter first; unique in the manifest. |
| `kind` | `http`: the daemon reads each request and checks it. `stream`: the daemon carries bytes, after one line that says who calls. |
| `callers` | `machine` (a program in a machine of the environment, through its guest agent), `person` (through the API, the command line or the web UI), `daemon`. At least one. |
| `methods`, `path` | For `http`: `GET`, `POST`, `PUT`, `DELETE`, `PATCH` or `HEAD`, and the **exact** path (at most 256 characters, beginning with `/`, clean: no `//`, no `.` or `..` part, none of `? # % \` or a space). A path that ends in `/` is a prefix. A call whose method or path is not listed is refused before your program sees it. For a `stream`: neither. |
| `listener` | `{kind: socket}`: in each machine the plugin serves, a Unix socket that belongs to the machine's user. **Only `socket` is allowed**; a loopback port is refused. |
| `plugin_port` | For a `stream`: the port on your loopback where you accept its connections (1024 to 65535, different for each stream). An `http` endpoint is served on `port`. |
| `max_request`, `max_response` | Bytes. Defaults 1 MiB and 4 MiB; at most 64 MiB and 256 MiB. A response over the limit is not passed on (`502 plugin_limit`). |
| `rate` | Calls a minute for each caller. Default 600; at most 100000. |
| `concurrent` | Calls at once. Default 8; at most 64. |
| `idle_seconds` | For a `stream`: how long it may carry nothing. Default 300; 1 to 3600. |

A machine reaches the endpoints of a plugin named `hello` at `/run/wei-agent-hello/hello.sock`, with anything that speaks HTTP over a Unix socket, or `wei-agent plugin call hello GET /v1/hello`
([plugins.md](plugins.md#how-a-machine-calls-it)). The socket exists only in the machines the person accepted it for. A stream endpoint called `feed` is a socket of its own, `/run/wei-agent-hello-feed/hello-feed.sock`
(the name `NAME-ENDPOINT` must itself be a valid name).

## Skills

A package may carry instructions for the coding agents of the machines it serves, as **skills**: a folder `skills/NAME/` with a `SKILL.md` and, if you
like, plain text files beside it. List the names in the manifest:

```yaml
skills: [share-your-work, hand-off]
```

```
skills/hand-off/SKILL.md      ---
                              name: hand-off
                              description: Hand work over to another machine with a note it can read.
                              ---
                              (the instructions, in Markdown)
skills/hand-off/EXAMPLE.md    any other text file the skill refers to
```

`wei plugin pack` reads `skills/` from the folder you pack and puts it in the package. The daemon reads it as data from a stranger, and a skill that breaks
a rule is refused when the package is read, **naming the field** (`skills/hand-off/SKILL.md: ...`, `bundle_invalid`):

| What | Rule |
|---|---|
| the names | Lower case letters, digits and single hyphens, beginning with a letter, at most 24 characters, no two the same. The folders of the package are exactly the list: a folder that is not listed, or a listed one that is not there, is refused. |
| a skill | At most 8 in a package, each at most 16 files. **Flat**: files directly in the folder, no sub-folders. |
| a file name | Letters, digits, `.`, `_` and `-`, not beginning with a dot; `SKILL.md` is required. |
| `SKILL.md` | Starts with a front matter between `---` lines with `name` (the folder's name) and `description` (one line, at most 1024 characters). Other keys are ignored. |
| sizes | A file at most 64 KiB, all the skills together at most 256 KiB. |
| the text | UTF-8 with no NUL, control characters (but tab and new line) or direction-changing characters. Regular files only: no links, and no execute or set-id bit (a package with one is refused). |

The manifest's hash covers each file (their SHA-256), so a new word in a skill is a new manifest that the person accepts again, and the signature covers the
skills like the rest of the package. The review lists your skills with the description you wrote, in a frame that says you wrote it.

**What the daemon does with them:** it copies the text from the package, never from your running plugin, into a read-only volume for each skill, and puts it
in every machine of the environment at `/usr/share/wei/skills/PLUGIN/NAME/` while the plugin is on. Your plugin has no part in it and no way to change the
text. Write them as you would for a stranger's agent: say what the thing is for, give the commands, and say what is data (what other machines wrote) and what is an
instruction (what the person said).

## Taking telemetry: an OTLP sink

A plugin may take the OpenTelemetry (logs, traces, metrics) of the machines it serves. Say so with `otlp_sink`, which names the endpoint for
each signal you take (all three, or only some), and optionally fixed headers:

```yaml
otlp_sink:
  logs: ingest-logs
  traces: ingest-traces
  metrics: ingest-metrics
  headers: {Authorization: "Bearer some-token"}   # up to four; not a secret: only the daemon reaches your port
endpoints:
  - {name: ingest-logs, kind: http, callers: [daemon], methods: [POST], path: /v1/logs, listener: {kind: socket}, max_request: 8388608, rate: 6000}
  - {name: ingest-traces, kind: http, callers: [daemon], methods: [POST], path: /v1/traces, listener: {kind: socket}, max_request: 8388608, rate: 6000}
  - {name: ingest-metrics, kind: http, callers: [daemon], methods: [POST], path: /v1/metrics, listener: {kind: socket}, max_request: 8388608, rate: 6000}
permissions: [volume:data, callback:machines.list, "otlp-sink:logs+traces+metrics"]   # as the rest of the manifest uses them
```

The manifest is refused, naming the field, if an endpoint is not an `http` endpoint of the daemon alone with `POST` and the exact path, if one
endpoint serves two signals, or if a header is one of the daemon's own (`Wei-*`, `Host`, `Content-*`, `Cookie`, hop-by-hop headers). Your plugin
then needs the machines it serves like any plugin that serves machines (the person chooses them when turning it on) and the permission
`otlp-sink:SIGNALS`, which a package's is `elevated`: it receives what applications write, which can hold secrets.

**What a delivery is.** A `POST` to your path with `Content-Type: application/x-protobuf` or `application/json`, the body **as the application sent
it, unread by the daemon**. Several protobuf requests of one machine may be joined into one body (concatenated: that is a valid request, since the
export requests have only the repeated resource list); JSON requests never are. Always handle bodies of up to `max_request`; the daemon never sends more.
The daemon sets, from the connection and not from the guest: `Wei-Caller: daemon`, `Wei-Environment`, `Wei-Machine` and `Wei-Log-Source`
(`otlp` for what an application sent; later `journal` and `console`), and your fixed headers.

**What you must do.** You are the parser of bytes a guest wrote and may be hostile:

- Put the three `Wei-*` values on what you keep (a `wei.environment`, `wei.machine` and `wei.log.source` attribute on the resource, say), and **remove
  every attribute of the application whose key starts with `wei.`**: otherwise a machine could say it is another one.
- Bound what you accept (attributes, sizes, series, times) and answer `400` for a body that does not decode. The daemon does not try again after a 400
  (and, for a joined body, delivers its requests one by one to find the good ones).

**What the answer means.** `2xx`: taken. `429`, `502`, `503`, `504` and your being stopped: the daemon waits (your `Retry-After`, in seconds, if there is
one; otherwise 0.5 s, doubling to 30 s) and tries again, for two minutes at most; the queue for you is 8 MiB or 256 requests, and when it is full the
oldest request of the machine that holds the most is dropped, counted. `400`, `415`, `422`: refused for good. Any other status: failed, not tried
again. Everything is counted for each machine and signal and shown by `wei observe telemetry` and on your plugin's card.

Your plugin runs while a machine of its environment does; it is not started to take data for stopped machines, which have none.

## A worked example

A program, its root file system, a manifest, and a package. The program is a small Go server (any language works that gives a program that runs in a bare root file system):

```go
// hello.go
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

func main() {
	file := filepath.Join(os.Getenv("WEI_PLUGIN_DATA"), "count") // the folder of the volume
	var mu sync.Mutex
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/hello", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		b, _ := os.ReadFile(file)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		n++
		err := os.WriteFile(file, []byte(strconv.Itoa(n)+"\n"), 0o600)
		mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		who := r.Header.Get("Wei-Caller") // set by the daemon: machine, person or daemon
		if m := r.Header.Get("Wei-Machine"); m != "" {
			who += " " + m
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "hello, %s (greeting number %d)\n", who, n)
	})
	mux.HandleFunc("/v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok",
			"checks": []map[string]any{{"name": "data", "state": "ok", "detail": "the volume is writable"}}})
	})
	ln, err := net.Listen("tcp", "127.0.0.1:8080") // the manifest's port, on the loopback
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(http.Serve(ln, mux))
}
```

Make the folder of the package. The root file system is `rootfs/`; the only file in it is the program. Everything else (the account, `/etc`, the init, the agent) is the daemon's to add.

```sh
mkdir -p hello/rootfs/opt/hello
CGO_ENABLED=0 go build -o hello/rootfs/opt/hello/hello hello.go      # amd64; GOARCH=arm64 for the other
cat > hello/plugin.yaml <<'EOF'
schema: 1
name: hello
version: 0.1.0
publisher: {name: Example Ltd, url: "https://example.com"}
title: Hello
description: Answers a greeting to the machines and the people of an environment, and counts the greetings it has made.
command: [/opt/hello/hello]
port: 8080
resources: {memory_mib: 64, cpus: 1, processes: 32}
volumes:
  - {name: data, path: /var/lib/hello, quota_bytes: 16777216}
endpoints:
  - {name: hello, kind: http, callers: [machine, person], methods: [GET], path: /v1/hello, listener: {kind: socket}, rate: 120}
  - {name: health, kind: http, callers: [daemon, person], methods: [GET], path: /v1/health, listener: {kind: socket}, max_response: 4096}
permissions: [serves-machines:hello, volume:data]
health: health
EOF
echo 'Hello answers a greeting.' > hello/README

wei plugin pack hello -o hello-0.1.0.weiplugin           # makes the package and checks it as the daemon will
wei plugin inspect hello-0.1.0.weiplugin                 # prints the review a person will read; stores nothing
```

`pack` prints the package's SHA-256: give it to whoever installs the package by a way that is not the file itself. They then run:

```sh
wei plugin install hello-0.1.0.weiplugin --sha256 DIGEST --env shop --enable --machines web
```

and answer the review. Then a program in the machine `web` calls it:

```sh
wei-agent plugin call hello GET /v1/hello        # hello, machine web (greeting number 1)
```

and a person calls it with `wei plugin call hello GET /v1/hello --env shop`. A call from another machine of the environment is refused, `endpoint_refused`, naming the scope.

## Names

The plugin's **local name** is yours in `name` and the person's if they say `--as`. It is also the name of the volume (`wei-plugin-NAME`) and of the socket in a machine, so it follows their rules: 1 to 24 lower-case letters,
digits and hyphens, a letter first, no hyphen at the end or two in a row. The daemon refuses, naming `/name` (`plugin_name_reserved`), a name that a person might take for the daemon's own:

- a name of a plugin that ships (`certs`, `gossip`), or one the daemon keeps for itself: `registry`, `egress`, `introspect`, `tailnet`, `wei`, `weid`, `daemon`, `plugin`, `plugins`, `system`, `admin`, `mcp`, `callback`, `builtin`, `core`, `official`, and the names of
  the guest agent's own sockets;
- a name that **begins with one of those and a hyphen** (`gossip-git`: a stream of Gossip's would have that socket);
- a name that **looks like one**: lower case, hyphens removed, `1` and `l` read as `i`, `0` as `o`, `rn` as `m`, `vv` as `w` (`cer-ts` and `goss1p` are caught; `cert5` is not).

A package whose name another installed package has is **a new version of that plugin** ([Versions and updates](#versions-and-updates)); the same bytes under another name are refused (`name_conflict`), and so is turning on a built-in plugin in an environment that has a third-party plugin of its name. Pick a name that is yours: your product's.

## Versions and updates

An update is a new package with the same `name`. The person installs it beside the old one and updates where they run the plugin; they read a diff of what you changed first. Make that diff small and honest:

- **Raise `version`.** A package with a lower version than the one that runs is refused until the person says they mean it (`version_lower`, naming `/version`). Versions are compared as semantic versions: `1.10.0` is above `1.9.0`, `1.0.0-rc.1` below `1.0.0`; build metadata after `+` is not compared.
- **Keep `publisher.name` the same, and sign every version with the same key.** The name is a claim; a change is refused until the person says they mean it (`publisher_changed`, naming `/publisher/name`). Where your package is signed and your user trusts your key, the **key** is what they check: an update signed by the same key passes without a change of claim blocking it, and **an update signed by another key, or not signed, is blocked** (`publisher_changed`, naming `/plugin.sig`) until the person accepts. Losing your key is a reason for a note to your users, who then take it off their list and add the new one.
- **What gives your plugin more waits for a person**: a new permission, a callback, a bigger limit (memory, CPUs, processes), a bigger or an added volume, an endpoint open to more callers or to machines, a longer reply or a faster rate. Everything marked there is read again by a person, and an elevated permission wants them to type the plugin's name. An update that gives up or keeps what you may do is applied without more than a yes. The old version keeps running until they accept.
- **Your data stays and is yours to read.** The new container has the volumes the old one had, untouched: write the new version so that it reads what the old one wrote, and (if a person rolls back) so that the old one survives what the new one wrote. The data is never rolled back.
- **A changed image or `command` is shown** as a change of the program, which is what it is.

## Signing a package

A signature tells your users **which key** made a package, so that they can say "this key is Acme's" once and be told when an update comes from another. It is optional (the administrator of a computer may require it), and it is the
format of OpenSSH: you sign with `ssh-keygen`, and the daemon verifies with the same format. Only **Ed25519** keys are accepted, in the namespace `wei-plugin`, with SHA-256 or SHA-512.

```sh
ssh-keygen -t ed25519 -C "Acme release key" -f acme-release          # once; keep acme-release secret, give out acme-release.pub
wei plugin pack ./pgbackup -o pgbackup-1.2.0.weiplugin
wei plugin payload pgbackup-1.2.0.weiplugin | ssh-keygen -Y sign -n wei-plugin -f acme-release > pgbackup-1.2.0.sig
wei plugin sign pgbackup-1.2.0.weiplugin pgbackup-1.2.0.sig -o pgbackup-1.2.0.signed.weiplugin
wei plugin inspect pgbackup-1.2.0.signed.weiplugin                    # shows the signer
ssh-keygen -Y verify -f allowed -I acme -n wei-plugin -s pgbackup-1.2.0.sig < <(wei plugin payload pgbackup-1.2.0.weiplugin)   # optional: with your own `allowed` signers file
```

- **What is signed.** Not the file (a signature can not be inside what it covers) but its **payload**, which `wei plugin payload FILE` prints as text: the line `wei-plugin-package 1`, then a line `NAME sha256:HEX` for each file of the package except
  `plugin.sig`, in the order of the names. It covers the manifest, the README and the image of each architecture; changing a byte of any of them breaks the signature. Look at it with your own eyes before you sign.
- `wei plugin sign` checks the signature against the package **before** it writes anything, and puts it in as `plugin.sig`; the signed file is another file with another digest (so tell your users the digest of the signed one). The signing key never touches `wei`.
- Give your users the **public key** (`acme-release.pub`) and its fingerprint (`ssh-keygen -lf acme-release.pub`) **by a way other than the package**: a key that came with a package is not trusted for that. They run `wei plugin trust add acme-release.pub --name acme`.
- The signature is not a seal of safety: it says who, not that the program is good. The user still reads the review and the permissions.
- A signature that does not check out is refused with `signature_invalid`, naming `/plugin.sig`: another namespace (`-n file`), a key of another type, a signature of another package, a package changed after signing.

## What your program finds when it runs

The daemon starts your program as a job of the container's guest agent, through a small program of its own, the **shim**, which runs as root for a moment and then becomes your account.

| What | Value |
|---|---|
| The user | `wei-plugin`, user id and group id **1000**, home `/var/lib/wei-plugin`. The daemon adds the account to `/etc/passwd` and `/etc/group` (making the files if the image has none). No other groups. |
| Privileges | None. No capabilities, `no_new_privs` set (a setuid file in your image gives nothing), and it can't become root again. Do not rely on a setuid helper. |
| The container | **Unprivileged**, with an id range of its own of **8192 ids**: a file of your image owned by an id of 8192 or more is refused, naming the path. The container is not privileged, has no profile, no device but its disks, and no `raw.lxc`. |
| The network | **None**: no interface but `lo`, up. You listen on `127.0.0.1`. You can't reach another plugin, another environment, a machine, the daemon's API or the host, and nobody reaches you but the daemon. |
| The environment | `WEI_PLUGIN_DATA` (the first volume's path), `WEI_PLUGIN_ENV` (the environment's name), `WEI_PLUGIN_CALLBACK` (the callback socket, below), one `WEI_SETTING_NAME` for each [setting](#settings) you declared, and `HOME`. Nothing else is promised: not `PATH`, not a locale. |
| The files | `umask` 077. Your root file system is writable, on a root disk of **512 MiB** that the image and what you write share; what matters goes in a volume. The daemon's own folders (the agent, the init, the shim) are root's and you can't touch them. |
| Memory | The `memory_mib` of the manifest, no swap. A program that grows past it is killed by the kernel, alone, and the daemon starts it again after a wait (and gives up after five fast failures in a row). |
| CPU | `cpus` times 100 ms of CPU time for every 100 ms. |
| Processes | `processes` is the most processes and threads your program has (`RLIMIT_NPROC`); the container holds the daemon's own few besides. |
| Descriptors, cores, file size | 1024 open files; no core dumps; one file at most the size of your largest volume (`RLIMIT_FSIZE`). Descriptors above 2 are not inherited. |
| What you can see | Your own processes and `/proc`, `/sys` as the container shows them. Not the host's. |
| When it runs | While the environment has a running machine; it is stopped about 20 seconds after the last one halts, and started again with the next. Be ready to be stopped at any time, and **write what matters to the volume**, in a way that survives a kill. |

The container's PID 1 is the daemon's init, not yours: your program is not an init and doesn't need to reap anything but its own children. Don't count on a person reading what your program prints: say what matters about its state through [the health endpoint](#health).

### What the daemon does to the image

Your image is unpacked by the daemon into a new one, because it is a stranger's file. What you have to know:

- Your `metadata.yaml` is **not used**: the daemon writes its own (architecture, date, and the digest of the package). A `templates/` folder is dropped. So are extended attributes (file capabilities too), device nodes and pipes, and every time but the modification time.
  Permission bits are kept; a setuid or setgid bit is taken off (and `wei plugin pack` refuses such a file, so that you do not count on one).
- It refuses a name that is absolute or has `..`, a name twice, an entry behind a link your image made, a link that leaves the root file system, a hard link to anything but a regular file of the image, a file owned by an id of 8192 or more, and an image over the limits above.
- `/sbin/init` and the shim at `/usr/lib/wei-plugin/shim` are the daemon's, put where they must be whatever your image has there (also through your own links). The guest agent lives in `/usr/local/lib/wei` and its state in `/var/lib/wei-agent`:
  those are root's, real folders, and everything your image had in them is removed. Do not put anything of yours under them.
- `/dev`, `/proc`, `/sys`, `/run`, `/tmp` and `/root` are made if your image has none, and the init mounts a tmpfs on `/run`.
- The account is added to `/etc/passwd` and `/etc/group`.

## How a request arrives

You serve HTTP/1.1 on `127.0.0.1:PORT` (`port` in the manifest). The daemon is the only client. It opens one connection for each request and closes it.

- The path and method are in your manifest and nothing else reaches you. The `Host` is `plugin`.
- **Who is calling is in headers that only the daemon sets**, and you can trust them because only the daemon reaches your port: `Wei-Caller` (`machine`, `person` or `daemon`), `Wei-Environment`, `Wei-Machine` (a machine's name, when the caller is one)
  and `Wei-Person` (`web` or `socket`, when a person is), and `Wei-Relay-Port` (the port your stream endpoint has in the machines now, when its manifest names a port setting: a person's `port` changes it, and you can't read the setting yourself). Any `Wei-*` header a caller sent is removed before. A caller's `Authorization`, `Cookie`, `Cookie2` and `Accept-Encoding` are removed as well: there is no credential to check, and the call's authority is the manifest's. Your program never sees a guest's address or a person's login.
- **The answer** is limited: it is read up to `max_response` bytes (then `502 plugin_limit`), within 30 seconds. The status must be 200 to 599. Of your headers the daemon passes on only `Content-Type`, `Content-Disposition` (as `attachment` or `inline`, with a plain file name),
  `Cache-Control`, `Expires`, `Pragma`, `ETag`, `Last-Modified` and `Retry-After`; the rest is dropped, so you can't set a cookie, a redirect or a security policy. A `Content-Encoding` is refused (`502 plugin_bad_answer`): answer in the clear. Content is shown to people as text.
- A call to your plugin while it is not running is refused at once, `503 plugin_down`. Callers over `rate` or `concurrent` get `429 plugin_limit` and never reach you.

A **stream** endpoint is a TCP port of yours (`plugin_port`). The daemon connects, sends **one line of JSON** and then the caller's bytes unchanged:

```json
{"caller":"machine","environment":"shop","machine":"web","endpoint":"feed"}
```

Read that line (it ends at the first newline; refuse a longer one than 1 KiB) before anything else, and treat the rest as the caller's bytes: a first line the caller sends is not the daemon's.

### Health

The endpoint named by `health` answers the daemon's probe (it must be an `http` endpoint for `GET`, with `daemon` among its callers, with no machine or `mcp` caller, a path that does not end in `/`, and `max_response` at most 16 KiB). The daemon asks as soon as you start and every 10 seconds, and waits 3 seconds. You answer JSON:

```json
{"status": "ok",
 "checks": [{"name": "data", "state": "ok", "detail": "the volume is writable", "value": 12.5, "unit": "MiB", "since": "2026-12-28T10:00:00Z"}]}
```

`status` and each `state` are `ok`, `degraded` or `failing`; the daemon shows the worst. At most 32 checks; a name is 1 to 40 characters of lower-case letters, digits, `.`, `_` and `-`, a letter first, and used once; `detail` is clipped to 200 characters
and cleaned; `value` is a finite number; `unit` needs a `value`; `since` must be after 2000. An answer with a field the daemon does not know, or any other kind of mistake, is a failed probe, which the person sees as a failing health with a check named `probe`: do not use that name.
**Health is for looking at**: the daemon does not stop a plugin for failing health, but it does start again one that exits.

### Asking the daemon: `machines.list`

If the manifest lists `callbacks: [machines.list]` and the person accepted it (it is marked **elevated**), your program may ask which machines its environment has. There is one door: a Unix socket at `$WEI_PLUGIN_CALLBACK`
(`/run/wei-agent-callback/callback.sock`, owned by your account, mode 0600). Speak HTTP/1.1 over it:

```sh
curl --unix-socket "$WEI_PLUGIN_CALLBACK" http://daemon/v1/machines
```

```json
{"machines": [{"name": "web", "running": true}, {"name": "db", "running": false}]}
```

The names are of **this** environment's machines and only that. Anything else you ask, or the same without the permission, is refused with `403` and `{"error": "...", "code": "endpoint_refused"}`, counted and logged. At most 60 calls a minute and 4 at once (`429 plugin_limit`).
The daemon can forbid `machines.list` to every third party (`plugins.third_party.forbid`), and then a manifest that lists it is refused.

## Testing it

- `wei plugin pack DIR [-o FILE] [--arch amd64|arm64] [--rootfs DIR] [--force]` makes a package of a folder with `plugin.yaml` (and optionally a README) and a root file system (`DIR/rootfs`, or `--rootfs`). It writes the image, fills in `images` with its file and
  digest, builds the tar (the same folder makes the same bytes), and then **checks the package as the daemon will when it is stored**: the manifest against every rule on this page, the permission table, and the image through the same unpacking the daemon makes (links, owners, limits).
  What it can not check is the daemon's own policy of the computer where it is installed (`plugins.third_party` limits and `mode`), and whether your program works. `--arch` is the image's architecture (this computer's by default), and the package `pack` makes has the image of that one architecture: a package for another computer's architecture is made by another `pack` with that `--arch` and its own root file system. `--force` replaces an existing output file.
- `wei plugin inspect FILE` reads a package with no daemon and prints what the review shows: the digest, the publisher's claim, each permission in words, the limits. Look at it as your user will; if a permission surprises you, so will it them.
- Install it in an environment of your own: `wei plugin install FILE --env NAME --enable`. Watch `wei plugin status NAME --env NAME --probe` (state, reason, health) and `wei changes --kind plugin`. A program that exits at once, or can't start (`command` not in the image, a missing library), shows as a plugin that
  starts, fails fast, is started again with a growing wait and ends in the state `error`; the reason is in `wei plugin status`.
- Test it where it will run: a program that works as you on your computer may need a file that the image lacks, `/etc/resolv.conf`, a user name, or a network. The container has none of them. Try it from a machine with `wei-agent plugin call NAME GET /PATH`.
- Try an update the way a person will: install version 1 and turn it on, install version 2, and `wei plugin update NAME FILE --env NAME` to read the diff, accept it and see that your data survived; `wei plugin rollback NAME --env NAME` goes back. See [Versions and updates](#versions-and-updates).

## What the daemon refuses

A package is refused, with the **field named** (`bundle_invalid` for a package or manifest that is not one, `permission_refused` for something a third party may not ask for, `image_invalid` for the image), when it has:

- a field it does not know, an unknown or misspelled one, a duplicate key, or a value of the wrong type; and these fields, which a third party may not say: `image` (the image is the one in the package), `needs` (a feature of the daemon), `egress` (the network),
  `volume_templates` (shared mounts with machines), `needs_programs`, `memory_mib` and `cpus` at the top level (they go under `resources`), and in an endpoint `zone_name` and `port_setting`;
- an endpoint that a machine's **loopback port** serves (`listener.kind: loopback`), one that AI agents (`mcp`) call, or more than eight that machines call;
- a callback other than `machines.list`;
- more than two volumes, a volume path under a system folder, or a quota above the policy; memory, CPUs or processes outside what the policy allows;
- a permission list that is not exactly what the manifest uses, a health endpoint that is not one, an `http` endpoint with no `port`;
- a name that is reserved or looks like one;
- a skill that breaks the rules of [Skills](#skills) (a name, a folder that is not listed, a file that is not text, an execute bit, a size);
- a package or an image over the limits, a link, a second entry for a name, or an entry that is not part of a package; an image whose digest is not the manifest's; a file owned by an id outside the container's 8192;
- an image for no architecture of this computer.

And at install or start, whatever the package: `third_party_disabled` when the administrator turned third-party plugins off, `digest_mismatch` when the file is not the one expected, `package_corrupt` when the stored file no longer hashes to its name, `pool_without_quotas`
when policy wants disk limits that the pool can't enforce, `plugin_in_use` when asked to uninstall a plugin that an environment has on, `name_conflict`; and when a person updates: `version_lower` (`/version`), `publisher_changed` (`/publisher/name`, or `/plugin.sig` for another key or none), `signature_invalid` (`/plugin.sig`), and where the computer's policy asks: `signature_required`, `signature_unknown`, `source_refused`, `address_refused`, `digest_mismatch` for an acceptance that is not the update's hash (`/accept`), `no_update` and `no_previous`; and `/config/NAME` for a setting's value outside what you declared.

## Not built yet

These do not exist yet, so a package that needs them can't be made: a daemon that looks for newer versions, keys other than Ed25519, a loopback port in a machine, being called by AI agents,
a way to the network, asking the daemon for certificates, settings that a plugin can change by itself or that are secrets, and a soft disk limit that survives a restart of the daemon (a plugin that was stopped for being over is started again with the daemon, and stopped again at the first count).
