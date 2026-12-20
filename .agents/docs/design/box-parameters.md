# Box parameters: answers a box asks for when it is built or when a machine is made (plan)

Asked for on 2026-12-25: "a box requiring parameters, which the user will be asked for on materialization".
Status: **plan, decided in outline by the owner (2026-12-25); nothing is built.** Numbered questions for the owner are at the end.

## Decisions (the owner, 2026-12-25)

| # | Question | Decision |
|---|---|---|
| 1 | Which boxes | **Every box**: built-in catalog entries, team entries in `/etc/wei/catalogs`, and boxes people package themselves (declared in the box's metadata). |
| 2 | When | **Both**, declared **per parameter**: `build` (baked into the built box) or `machine` (given for each machine, before anything is created). |
| 3 | Asking | The web launch dialog (and the catalog build dialog for build-time ones) shows a field for each parameter, with its description, a pattern check and a hidden field for a secret, and won't start until the required ones are filled. `wei up` and `wei box catalog build` prompt on a terminal. A Vagrantfile can give every answer. Without a terminal a missing required answer is refused, naming every missing parameter and the Vagrantfile line to add. |
| 4 | Secrets | Allowed, marked `secret: true`. Asked with no echo or in a hidden field, never shown again; never in a log, operation, change log, argument, environment variable or Incus config; kept in the machine's secret volume like the service password. A Vagrantfile may give one only from a file or from the environment of `wei up`, never as text. |

## What exists, and what it already does for us

- **Service options** ([catalogue-boxes.md](catalogue-boxes.md), *As built: phase 2*): an entry's `options:` have `description`, a required `default`
  and an anchored `pattern`; `MachineSpec.service_options` (16 keys, 256 characters); `i.service_option KEY, VALUE` in the provider block;
  `Set.ServiceOptionErrors` (shared by the real engine's `checkSpec` and the fake) refuses an unknown name or a value that does not match with
  `/machines/N/service_options/KEY`; template words in `first_boot`, `credentials.files` and `connection`; `password` is reserved and special
  (generated, or given, kept in the credentials volume, read back as `***`, cleaned out of first-boot output).
  Options reach a script as **files of the credentials volume** (k3s's `kubeconfig_mode` is a `files:` entry the first boot reads).
  A change after the machine exists is stored and does nothing; `up` says so.
- **Secret volumes** ([volumes.md](volumes.md)): the daemon holds the files (`volumes-secrets.json`, 0600), the guest agent projects them to a tmpfs,
  write-only from the host, never returned, never in the change log (key names only); `SecretLikeVolumeKey` spots names that look secret.
- **The CLI** has `App.IsTerminal` and `App.ReadSecret` (no echo, `term.ReadPassword`).
- **Egress** already settled how a secret is given to a Vagrantfile project: never as text; the person adds it by file or stdin
  (`--header-from-file`). Same rule here.
- **Box images** carry `provision.*` properties set by the daemon (`box.Props`, `PropCatalog*`).
- **MCP and introspection** have no tool that makes a machine or a box (the tools are terminal, screen, observe, introspection).
- **Vagrant's public documentation** (clean room; pages read, no source):
  `https://developer.hashicorp.com/vagrant/docs/vagrantfile/vagrant_settings`,
  `https://developer.hashicorp.com/vagrant/docs/boxes/format`, `https://developer.hashicorp.com/vagrant/docs/vagrantfile/tips`.
  Findings: Vagrant has **no** mechanism for a box to declare parameters or prompt at `up`; a box may embed a Vagrantfile (defaults for its users) and
  `metadata.json` keys other than `provider` are not defined; a Vagrantfile reads the environment with `ENV[...]` and marks values hidden with
  `config.vagrant.sensitive`. So this is our own feature; `from_env:` and the masking of values follow what Vagrantfiles already do.

## A parameter

One shape for catalog entries (`entry.yaml`, built-in and team) and for a box's metadata. It **replaces** `options:` (nothing was released, so no
second spelling in the entries).

```yaml
parameters:                   # a list, so that a form keeps the author's order; at most 16
  - name: database            # ^[a-z][a-z0-9_]{0,31}$
    title: Database name      # optional, up to 60 characters
    description: The first database, made at the first start.   # up to 300
    when: machine             # machine (default) | build
    required: false           # true: no default, an answer is needed
    default: app              # not for a required or a secret parameter; must match the pattern
    pattern: "^[a-z][a-z0-9_]{0,62}$"   # anchored (^ ... $), up to 200 characters, Go's RE2
    max_length: 256           # optional, up to 1024; the default is 256
    secret: false             # true: hidden, never shown again, machine-time only
```

Rules, enforced by one loader (`catalog.ParseParameters`) for both sources, each refusal naming its pointer (`/parameters/N/field`):

- **Untrusted text.** The declaration of a box someone else packaged is hostile input. Sizes above are hard caps; a title, a description and any
  text are single-paragraph UTF-8 with no control character, shown only as text (never HTML or Markdown, in the web, the CLI or an MCP answer).
  RE2 has no backtracking, so a pattern is linear in the value; the cap on its length and `max_length` bound the work, and a repeat count above
  1000 is refused as Go does. The default must match its own pattern.
- **Reserved names** (`/parameters/N/name`): `password` (the service's own, see below), the template words `machine environment host port version arch`,
  and any name that starts `wei_`. A box cannot ask for a name the daemon uses.
- **Names that look secret** (`SecretLikeVolumeKey`: password, token, key, secret, in the languages it knows) must be `secret: true`, or are refused
  (`/parameters/N/name`). It is a nudge against a secret baked into a box as a plain answer.
- `secret: true` with a `default` is refused (`/default`: a default secret is a published one); with `when: build` is refused (`/when`, see below).
- `required: true` with a `default` is refused (`/required`). Otherwise a default is required, as for options today: a box starts with no answers.
- A value is single-line UTF-8 with no control character (multi-line values such as a certificate are a later phase, question 5).
- **Where it is allowed:** `when: build` only in a catalog entry (a recipe has a build to put it into). A packaged box has been built by its author:
  `when: build` in box metadata is refused at `/parameters/N/when` (question 3).

The declaration is in the recipe hash (with `omitempty`), so a changed declaration is an `outdated` box, as any recipe change is.

### Service options become parameters

Every `options:` entry is a machine-time parameter; nothing else changes about them. In detail:

- Entries: `options:` becomes `parameters:` (the seven built-in entries are edited once). `password` stays **the daemon's reserved, built-in parameter
  of every service entry**: optional, `secret: true`, generated when absent, 8 to 128 of `A-Za-z0-9._~-`. An entry may not declare it (as today).
- API and Vagrantfile: the field is `MachineSpec.parameters` (the old `service_options` is removed: only our own clients write it). **`i.service_option`
  stays as a permanent alias of `i.parameter`** (one `alias` in `loader.rb`), so every Vagrantfile and e2e scenario that exists keeps working.
- Template words and files are as today, extended (next sections). `{{name}}` of a parameter stays valid in `first_boot[].env`, `credentials.files`
  and `connection`, with one new refusal: a **secret** parameter is refused in `env`, `args` and `connection` at load
  (`/first_boot/N/env/K`: "read it from `$WEI_PARAMETERS_DIR/NAME`"); it may be in `credentials.files` (that file is what the app machines read, and the
  entry's author decides to publish it).

## Where the declaration lives

| Box | The declaration is | Read by |
|---|---|---|
| A catalog entry (`wei/...`, `catalog/...`) | `parameters:` in `entry.yaml`, **today's entry** | `GET /box-catalog` (`CatalogEntry.parameters`); the machine's answers are checked against it |
| A box someone packaged or added | the image property `provision.parameters`: canonical JSON of the same list, at most 8 KiB | `GET /boxes` (`Box.parameters`) |

`wei package --parameters FILE` (YAML or JSON, the list above) writes the property when it publishes a machine as a box
(`POST .../:package` gets an optional `parameters` list). A box file that comes in by `wei box add` (a unified Incus image) may carry the same list in
its `metadata.yaml` `properties`; the daemon reads it with the same strict loader and **refuses the box** on any problem, naming the pointer, instead of
adding it without. The daemon then writes the property itself, canonical, and it **drops every other `provision.*` property of the archive**
(the daemon sets `managed`, `box`, `box_version`; only the daemon sets `catalog*`). That second point is a real risk to test first (see the test plan): if Incus merges an imported image's own properties, a foreign box could claim to be a catalog box. An image from an image server
(`images:debian/13/cloud`) declares nothing. A Vagrant-format box (`metadata.json`) cannot declare any: other keys of `metadata.json` are ignored, never
read as parameters.

## Build-time answers: a box for each set of answers

Only catalog entries; only non-secret.

- **Use.** `{{name}}` is allowed in `build[].env` values and nowhere else of a build (not in script text, `run:`, a download's URL or a host: the egress list
  must stay a fixed list the loader can check). A script reads `$NAME`.
- **Key.** The box for (entry, version, type) keeps its alias when every answer equals its default
  (`provision-box/c/wei/postgres@17`, as today, so nothing is renamed). Any other set gets a variant suffix on the alias's version:
  `provision-box/c/wei/postgres@17~3fa9c1d2b7e0`, where the 12 hex digits are the SHA-256 of the sorted `name=value` lines of the answers that
  **differ from their default** (so adding a parameter with a default later orphans no box). The loader refuses `~` in an entry's versions.
  Image properties: `provision.catalog_answers` (the non-secret answers, canonical JSON, at most 4 KiB; **visible to anyone who can list the image**),
  and `provision.catalog_variant` (the digest).
- **Hashes.** The *recipe hash* stays offline and static and does **not** include answers: it describes the recipe. The *build hash* becomes
  recipe + base fingerprint + answers digest. `outdated` is per variant; `box update` rebuilds each variant with its own answers.
- **API.** `CatalogBoxCreate.parameters` (the answers); `CatalogBox` has one record per variant (`variant`, `answers`); `BoxCatalogRef` gets `variant`
  and `answers`; a build-time answer on a non-catalog box is refused (`/machines/N/parameters/NAME`).
- **Choosing the box.** `MachineSpec.parameters` is one flat map. The daemon splits it by each parameter's declared `when`; the Vagrantfile and the
  dialogs need only one syntax. The build-time part picks the variant (the spec's box resolution is entry, version, type, answers digest);
  `up` builds the variant inline when it is missing, as stage one of the `up`, with those answers.
- **A cap.** At most **8 variants** of one (entry, version, type): the ninth is refused at `/machines/N/parameters` saying to `wei box remove` one.
  A build is a few hundred megabytes; unbounded answers would fill the disk.
- **A machine keeps the box it was made from.** Changing a build answer later is a different box: the machine is unchanged, `up` says that the box now
  asked for is another variant and that `destroy` and `up` makes a machine from it. `SpecHash` includes the digest, so it is a pending change, as a changed
  `box` is today.

### Build-time secrets: not allowed

`secret: true` with `when: build` is refused at load (`/parameters/N/when`). The argument:

1. A build bakes the answer into the image's file system. **Every machine made from the box holds it, and so does everyone who can read the image**
   (`incus image export`, or `wei package` of any machine made from it, which hands the box on). There is no "never shown again" for a file in a root
   file system, and no rotation but a rebuild of the box and of every machine.
2. The box would carry one person's secret into a box that is cached, listed and possibly shared; the box's identity (alias, hash) would then depend
   on a value that must not be written down.
3. What a build needs a secret for (a private package repository, a release behind a token) has a better route that already exists: the **egress
   service injects a header at the proxy** for an inspected destination, so the build machine never holds the value ([egress.md](egress.md)).
   What a *service* needs at run time is a **machine-time** secret, which does not touch the image.

So the rule is simple: a build-time parameter is public information about how the box was made (it is in the image's properties), a machine-time one may
be secret. The name nudge above stops "token" and "password" from being declared as plain build-time parameters.

## Machine-time answers: where they live and how a script gets them

- **The volume.** Every machine whose box declares machine-time parameters gets a daemon-made **secret volume `<machine>-parameters`**, with only that
  machine as a member, projected to `/run/wei/volumes/<machine>-parameters/` (a tmpfs, mode 0400 as secret volumes are). One file for each answered
  parameter, named by the parameter, holding the value exactly (no newline added). Non-secret answers are there too, so a script has one place to look.
  It is a **separate volume from the credentials volume** because that one is shared with the app machines (membership is the permission), and the parameters
  of a service (a licence key, a setting) are not for them. A service entry that wants an app machine to see a value puts it in `credentials.files`.
- **Scripts.** Catalog first-boot scripts get `WEI_PARAMETERS_DIR` (a path, never a value; like `WEI_CREDENTIALS_DIR`) and read `$WEI_PARAMETERS_DIR/NAME`.
  Non-secret `{{name}}` words keep working as today. A packaged box's own boot script, or a Vagrantfile provisioner, reads the same files. The agent's
  `service/1` is not needed for a box that is not a service: the files are there from the machine's start (the volume is made before the machine starts,
  like the credentials volume).
- **Source and change log.** The volume's `Source` is `plugin:catalog` for entries and `box` for others; it is counted as the Vagrantfile's by `ChangeByClass`
  when the answers came from there, `daemon` otherwise. Its change-log lines have key names only, never values.
- **Lifetime.** Deleted with its machine (an answer is given again when a machine is made again; question 7).
- **The stored spec.** Non-secret answers are in the stored spec and spec reads show them. A secret answer is held in the stored spec (0600 state
  directory, as the password is) **only from the `PUT` until the machine has been made and the volume holds it**; then the stored value is replaced by
  `***` and the volume is the one copy. Spec reads always show `***`. A client that sends `***` means "keep what is held"; as a new value it is refused
  (as for the password). A second `up` of an existing machine never needs to send a secret again; one that creates it again does.
- **Output hygiene.** `CredentialValues` (what the first boot's output is cleaned of) grows to every secret answer of the machine. A refusal never repeats a
  secret's value, only the pointer and the pattern. `user.wei.service` in the Incus config records names and `set` only. Secrets are never in
  `PUT` logs, the operation's request, an argument or an environment variable of any process, the audit, or an Incus device or config key (tests below).

## The Vagrantfile

```ruby
config.vm.define "db" do |m|
  m.vm.box = "wei/postgres"
  m.vm.provider :incus do |i|
    i.parameter "database", "shop"                    # a literal: fine for a non-secret parameter
    i.parameter "locale", "ja_JP.UTF-8"               # build-time or machine-time: the box's declaration says
    i.parameter "license_key", from_env: "SHOP_LICENSE"     # read from the environment of `wei up`
    i.parameter "client_cert_pin", from_file: "secrets/pin" # read by the CLI, relative to the Vagrantfile
    i.service_option "database", "shop"               # the old name; the same as i.parameter
  end
end
```

- One verb for both times: the daemon decides by the declaration. `from_env:` and `from_file:` work for any parameter; for a **secret** one they are
  the **only** forms.
- The **loader** (Ruby) only reads: it records for each answer whether it was a literal, an environment name or a file, and the **CLI** reads the
  value when it builds the spec (file: a regular file, at most 4 KiB, UTF-8, one trailing newline removed; an unset variable or an unreadable file is a refusal naming the line).
  The CLI then checks the box's declaration (it asks for it, see below) and **refuses a literal for a secret parameter**:
  `Vagrantfile line 12: "license_key" is a secret; give it with from_env: or from_file:, not as text`.
  The daemon cannot tell where a value came from, so this rule is the CLI's (the one reader of a Vagrantfile); a REST client is a person with the token.
- A secret is never an argument of `wei up`. A non-secret answer may be: `wei up -P db.database=shop` (`MACHINE.NAME=VALUE`, repeatable); a secret one
  by `--parameter-from-env db.license_key=SHOP_LICENSE` or `--parameter-from-file db.license_key=./key`. `-P` with a secret parameter is refused with that advice.
  `wei box catalog build ENTRY -P name=value` is the same for build-time ones.
- `config.vm.box` of a URL or a file not yet added has no declaration the CLI can read before the box is fetched; the daemon's refusal carries it (below).
- Unknown names, a name set twice, and parameters on a box that declares none are refused naming the Vagrantfile line.

## The flows

**API (the shape, not the text).** Add a `Parameter` schema (the declaration above); `CatalogEntry.parameters`, `Box.parameters` (declaration) and
`Box.answers` (a catalog variant's build answers); `CatalogBoxCreate.parameters`; `BoxLaunch.parameters` (machine-time answers; build answers of a box
are the box's); `MachineSpec.parameters` (replaces `service_options`: `maxProperties 16`, values `maxLength 1024`); `Machine.parameters`:
`[{name, secret, set, value}]` with `value` only for a non-secret; `PackageRequest.parameters`; a new `ParameterProblem` carried in an error's
`metadata.fields` (the 400's existing list of pointer and reason), whose entry for a missing parameter holds the **declaration** so that one round trip is
enough for a client that did not know the box. Remove `CatalogOption` and `CatalogService.options`. Then `npm run gen`.

**`wei up` on a terminal.**
1. Load the Vagrantfile; for each machine to be **created** (not one that exists: nothing is asked for a machine already there) get the box's declaration
   (`GET /box-catalog`, `GET /boxes`).
2. Take answers from the Vagrantfile and `-P` options; for each required parameter still missing, and each optional one only with `--ask-all`,
   prompt: `db.license_key (SHOP licence key, secret, required):` with the description, the pattern's failure text and, for a non-secret one, the default in
   brackets. A secret is read with `ReadSecret` (no echo) and **asked twice**; a mistake re-asks (three tries, then a refusal). Ctrl-C leaves nothing made.
3. `PUT` the spec, then `:up`. The daemon checks again (it is the authority) before it creates anything; a build-time answer builds its variant first.

**Without a terminal** (stdin is not a terminal, or `--no-prompt`) it is refused with **all** missing parameters at once, each with its Vagrantfile line:

```
Error: The daemon refused what the Vagrantfile asks for:
  machine "db" (wei/postgres): 2 required parameters have no answer:
    license_key (secret): add to the provider block of "db": i.parameter "license_key", from_env: "LICENSE_KEY"
    team:                 add to the provider block of "db": i.parameter "team", "NAME"
```
(A secret's hint never suggests a literal.) JSON pointers are `/machines/0/parameters/license_key` and `.../team`.

**The web.**
- **Launch dialog** (`LaunchDialog.tsx`): a **Parameters** group, above "More options" and open when any is required, with a field for each machine-time parameter of the
  box (from `Box.parameters`): label (title or name), description as help text, the default as a placeholder or value, a marked required star, the pattern's check on
  blur and on submit with the daemon's refusal shown at its pointer as the form shows others (`/parameters/NAME`), and for a secret an `<input type="password"
  autocomplete="new-password">` with a Show toggle that is **off** each time and whose value is held only in a signal, never in storage, the URL, or the
  operation list, and cleared on close or success. **Launch** stays disabled until the required ones are filled and valid. A catalog variant's build answers are
  shown read-only ("built with locale = ja_JP"); the box is its own.
- **Catalog build dialog** (`CatalogSection.tsx`): the same fields for `when: build`, above Build; the row's "built here" lists variants (`17`, `17 (locale=...)`)
  with Build again for each. A box that needs build answers and is launched from "Launch a machine" after the build goes straight to the launch dialog.
- The Boxes page offers launch from a **catalog row that is not built yet** later (it chains the two dialogs; question 10).
- The machine page shows the parameters (`name`, value or "set", "secret") under the Service pane or Overview; a secret has no Reveal.

## Changing an answer after the machine exists

- The **file** in `<machine>-parameters` follows the latest answer at the next `up` (the projection is atomic and has generations, so a reader sees the
  old or the new file, never half).
- What does **not** follow today is what a script wrote from the old answer (k3s's config file, a database's role). Whether a changed answer is then
  **re-applied** (a re-run of some of the entry's steps at provision time) is being decided for k3s's options by another piece of work, and **this design
  must agree with its result**. The hook is one function, `engine.ParametersChanged(machine, old, new) []string` (names whose answer differs), called by `up`
  after the credentials and parameters volumes are in step and before provisioners:
  - today it only makes `up` print `parameter "kubeconfig_mode" changed; the machine keeps what it was set up with`, as `service_options` do now;
  - if the k3s result is "re-apply at provision time", an entry declares **per parameter** `reapply: <step name>` (a named list of steps under the entry's
    `service.reconfigure`) and `up` runs those steps with the new files; a parameter with no `reapply` keeps the note. The declaration key is reserved now, and
    refused until then (`/parameters/N/reapply`: not supported yet), so no entry uses it before the semantics are settled.
- A changed **build-time** answer is another box variant (see above); an existing machine never changes box.
- Changing a secret rotates only the file. A script that must also change what it set up with the old secret is the `reapply` case.

## Refusals

The daemon's refusals (`Refuse what isn't supported, naming the field`); all name the value nowhere for a secret.

| Pointer | When |
|---|---|
| `/machines/N/parameters` | parameters on a box that declares none; more than 16; a ninth variant; a required answer missing (**one** refusal lists every missing name in its `fields`) |
| `/machines/N/parameters/NAME` | an unknown name (listing the box's names); a value that does not match the pattern (the pattern is shown, a secret's value never); too long; a build-time answer for a box that is not built from a recipe; `***` given as a new value; a secret asked with no value |
| `/machines/N/box` | a version or type with no box for these answers |
| `/parameters/N/name`, `/pattern`, `/default`, `/required`, `/when`, `/secret`, `/max_length`, `/title`, `/description`, `/reapply` | the declaration (a catalog entry's file, a `wei package --parameters` file or a box's metadata): reserved or secret-looking name, not anchored, too long, not RE2, default fails its pattern, secret with a default or with `build`, `build` in a packaged box, text with a control character, an unsupported key |
| `/first_boot/N/env/K`, `/build/N/env/K` | a secret `{{word}}` in an environment or argument; a `{{word}}` of a build-time parameter anywhere but `build[].env` |
| `/parameters` (box add) | a box archive whose declaration is refused (the box is not added) |
| CLI only, Vagrantfile line | a literal for a secret parameter; an unreadable `from_file`; an unset `from_env`; `-P` for a secret; no terminal and a missing answer |

## MCP and AI clients

- Today no MCP or introspection tool makes a machine, a box or an answer, so nothing changes. The rule for the day one does: **an AI client never gives or
  reads a secret answer**; a tool that creates a machine accepts non-secret answers only, **and** only for a client whose grant (a new `MCPAllow` kind,
  not an existing one) says so, **and** a secret parameter with no answer is a refusal ("ask the person"), never a request the client can satisfy.
- The declaration is **untrusted text from the box**. Any tool that lists parameters says so, quotes it as data (as `screen_apps` does for a machine's own
  text) and cuts it to the caps above, so a description cannot carry instructions to the model.
- A tool result, a resource or a log line carries `name`, `secret`, `set` and the non-secret value, never a secret value. Inside a machine, the introspection
  endpoint is the guest's own; the guest can read its own parameters volume as it can read its own password, which is the point of putting it there.
- `wei up` and the web's prompts are for a person; an AI client driving `wei up` through a terminal tool sees the prompt like any program and cannot be
  stopped from typing there, which is the same as for `sudo`. The no-echo read keeps the secret out of the terminal capture the tool takes.

## Phases

1. **The declaration and machine-time, non-secret.** `catalog.ParseParameters`, `options:` to `parameters:` (the seven entries), `MachineSpec.parameters`,
   `i.parameter` with `i.service_option` kept, `Set.ParameterErrors` (replaces `ServiceOptionErrors`), `BoxLaunch.parameters`, `Box`/`CatalogEntry.parameters`, `wei up` prompts and
   the no-terminal refusal, the launch dialog's fields, the parameters volume with non-secret answers, `WEI_PARAMETERS_DIR`. The password stays as is.
2. **Secrets.** `secret: true`, `from_env`/`from_file`, no-echo prompt twice, hidden web field, the held-until-made spec rule, the cleaned output, the audit tests,
   the `{{secret}}` refusals. The password joins this model (question 1).
3. **Build-time answers.** Variants (alias suffix, properties, hashes, the cap), `CatalogBoxCreate.parameters`, `box catalog build -P` and prompts, the catalog
   build dialog, `box outdated`/`update` per variant.
4. **Packaged boxes.** `provision.parameters`, `wei package --parameters`, reading a box file's declaration, dropping foreign `provision.*` properties.
5. **Re-apply** (`reapply`), when the k3s decision is made.

## Test plan

- **Unit.** `ParseParameters` table tests for every refusal in the table (each pointer), RE2 limits, size caps, reserved and secret-looking names, Unicode
  and control characters; `ParameterErrors` (unknown, mismatch, secret never echoed, `***`); variant digest (order of answers, defaults left out, the empty set is
  the old alias); the loader's `from_env`/`from_file` and the literal-for-secret refusal; prompt logic with a fake terminal (no echo, twice, retries, Ctrl-C, no terminal).
- **Fakes.** `enginetest` and `incustest` get parameters volumes, the variant boxes and a `World` knob that records every string that reaches an operation,
  the change log, the Incus config and any process argument or environment; the real engine and the fake share `ParameterErrors`.
- **Real Incus (podman scenario `box_parameters`).** A team entry with a required secret and a build-time parameter; `up` with `from_env`; the machine reads
  `$WEI_PARAMETERS_DIR/NAME`; then a sweep for the value in the operation's events, `changes.jsonl`, `incus config show`, `ps` and `/proc/*/environ` of the first
  boot, the daemon's log and `volumes.json`, expecting none; a build with one non-default answer makes the `~` variant and the second `up` does not rebuild.
- **The rule the AGENTS file asks for:** a bug found on a real Incus gets the fix, a fake, and a failing test. First suspect: an imported box whose
  `metadata.yaml` claims `provision.catalog*`; **fails on the current code if Incus merges the archive's properties**.
- **Web.** `launch.test.tsx` and `e2e/launch.spec.ts`: required fields block Launch, pattern error at the field, a secret field is `type=password`, empty after
  close, never in the DOM text, the request body or `localStorage`; the catalog dialog's build fields.
- **Docs.** `docs/catalog.md` (declaration for entry authors, the Vagrantfile syntax), `docs/vagrant-compat.md`, `docs/cli.md`, a new section in `docs/concepts.md#box`.

## Open questions for the owner

1. **The fixed password.** Decision 3 of [catalogue-boxes.md](catalogue-boxes.md) allows `i.service_option "password", "dev-password-1"` as text; rule 4 forbids secret
   text in a Vagrantfile. Both can't hold. *Recommend:* keep the literal for `password` only, as a development convenience the owner already chose (a project that
   commits it commits a development password), and add `from_env:`/`from_file:` for it. Every other secret follows rule 4.
2. **Rename and alias.** Remove `options`, `service_options`, `CatalogOption` for `parameters` at once (nothing is released), and keep `i.service_option` forever as a
   one-line alias? *Recommend:* yes.
3. **Build-time parameters in a packaged box.** A packaged box was built by its author, so `when: build` has nothing to bake into; refuse it at `/parameters/N/when`.
   *Recommend:* refuse; revisit if boxes ever get recipes of their own.
4. **The variant cap** of 8 per (entry, version, type). *Recommend:* 8, a setting later if anyone needs more.
5. **Multi-line values** (a certificate, an SSH key). *Recommend:* not in phases 1 to 3; later `multiline: true`, allowed only from a file or a hidden textarea.
6. **Packaging a machine that held secret answers.** A first-boot script may have written the value into the machine's disk (a config file), and the box would carry it.
   The daemon cannot tell. *Recommend:* `wei package` and the web say so in a warning naming the secret parameters; do not refuse.
7. **Lifetime of `<machine>-parameters`.** *Recommend:* deleted with its machine, so that no secret outlives it; the next machine is asked again. (The credentials
   volume stays with its environment, as built.)
8. **Asking for optional parameters.** *Recommend:* `wei up` asks only for required ones, `--ask-all` for the rest; the web dialog always shows all, with defaults.
9. **`from_file` location.** *Recommend:* any regular file the CLI user can read (absolute or relative to the Vagrantfile), at most 4 KiB; warn when it is group- or
   world-readable. No `~` expansion surprises: `File.expand_path` of the Vagrantfile's directory only.
10. **Launch from a catalog row that is not built.** The two dialogs chain (build answers, then machine answers). *Recommend:* phase 3, after the rest.
11. **Environment names.** Only the explicit `from_env: "NAME"`, never an automatic `WEI_PARAM_*` lookup (a stray variable must not become an answer).
    *Recommend:* explicit only.
12. **Re-apply** (`reapply`, phase 5) and `ParametersChanged`: must agree with the k3s options decision made elsewhere; this document should be updated
    when that result is known. *Recommend:* wait for it, keep the key refused until then.
13. **MCP.** Confirm "no AI client ever gives or reads a secret answer, and a future tool takes non-secret answers only under a new grant".
    *Recommend:* confirmed as written.

### The owner's answers (2026-12-25)

- 5: multi-line values are allowed; the web UI shows a single-line field unless the declaration asks for more (a `multiline: true` key, to be
  added to the declaration).
- 6: packaging a machine that holds secret answers gives a warning, not a refusal.
- 7: the parameters volume is deleted with its machine.
- 8: `wei up` asks only for the required parameters; `--ask-all` asks for the rest.
- 9: `from_file` reads a regular file of at most 4 KiB; optionally the value is the file's content **base64-encoded** (for a binary file such as a
  keystore), e.g. `from_file: "x.p12", encoding: "base64"`. The value's limit (1024 characters today) must grow to fit (4 KiB in base64 is 5464).
- 11: "maybe no": no automatic `WEI_PARAM_*` lookup for now, only an explicit `from_env:`; may be revisited.
- 13: the MCP rule as proposed.
- Asked to elaborate or still open: 1 (the owner asks whether a Vagrantfile can use `ENV[...]` for a secret), 2, 3 ("I don't think so"), 4 (why 8),
  10 (why phase 3), 12.
- Then (2026-12-25) the owner followed the recommendations on the rest:
  - 1: `ENV["X"]` in a Vagrantfile counts as `from_env: "X"` (the loader's own `ENV` marks the strings it returns); a secret written as text
    is refused; `password` keeps its literal form (decision 3 of the catalog plan).
  - 2: everything is renamed to `parameters` / `i.parameter`, and `i.service_option` is dropped with no alias (nothing is released); the
    repo's scenarios and docs are updated.
  - 3: a packaged box may not declare `when: build` parameters.
  - 4: a setting `catalog.max_variants` (default 8); the refusal names the variants no machine uses.
  - 10: phase 1 has "Launch" on a catalog entry that isn't built (build, then launch); phase 3 adds the build answers to that flow.
  - 12: (b), per-parameter re-apply steps; superseded in shape by the owner's next point: the box itself knows the lifecycle of the
    application inside and advertises it (see the lifecycle design, to be written).

### Re-apply: see the lifecycle design

Question 12 and phase 5 (`reapply`, `service.reconfigure`) are **superseded** by [box-lifecycle.md](box-lifecycle.md): a parameter declares `apply: refuse|none|configure|restart` (default `refuse`, today's behaviour), the box declares its launcher and hooks, and a change that needs a restart is shown as "restart pending" and prompts in `wei up` and the web UI. `ParametersChanged` stays and returns each changed name with its `apply`.

## As built: phase 1 (2026-12-25)

What exists, and where it differs from the plan above. Items marked **proposed** were not answered by the design or the owner; the cautious option was taken and they can be changed.

**API and names.** `MachineSpec.parameters` (map name to text, at most 17 entries: 16 declared and the daemon's `password`; a value at most 5464 characters, so that 4 KiB in base64 fits) replaces `service_options`.
`BoxLaunch.parameters` is the launch's answers. `CatalogEntry.parameters` and `Box.parameters` are the declaration, as `api.Parameter` (name, title, description, when, required, default, pattern, max_length, secret, multiline, apply);
`password` is the first of an entry's parameters, `secret: true`, and the only secret one. `CatalogService.options` is gone. `i.service_option` is gone with no alias.

**Declaration** (`internal/catalog/parameters.go`). `parameters:` is a list in `entry.yaml`. Refused naming `/parameters/N/field`: `when: build`, `secret: true` and `apply: none|configure|restart` ("not supported yet"), a name that looks like a secret's file name,
a reserved name (`password`, `machine`, `environment`, `host`, `port`, `version`, `arch`, a `wei_` prefix), a bad pattern (RE2, anchored `^...$`, at most 200 characters), a default that does not match its own pattern,
`required` with a default, no default without `required`, more than 16. Pattern required: **proposed** (the design said "pattern or max_length"; a pattern is the cautious choice for a value that reaches a script).
The declaration's `max_length` may go up to 5464 (the design said 1024; base64 `from_file` needs it). Parameters belong to a **service** entry only: **proposed** (an entry that is not a service and declares some is refused "parameters belong to a service in this version"; a packaged box's declarations are a later phase).
The recipe hash includes name, default, pattern, required, max_length and multiline of each parameter, not the title or description.

**Checks.** A value is checked in `api.Parameter.CheckValue`, shared by the daemon and the CLI's prompt: UTF-8, at most `max_length` characters (256 when the entry says none), no control character (a `multiline` parameter allows a line break and a tab), the pattern.
A refusal names `/machines/N/parameters/NAME` (`/parameters/NAME` in a launch) and never the value. A required parameter with no answer is refused **before anything is made**, in `Up` (only for machines that do not exist yet) and in `LaunchBox`, naming every missing name.
A machine name longer than 52 characters is refused when its box has parameters (the volume's name would pass 63).

**`apply: refuse`, enforced.** `Entry.ParametersChanged(was, now)` lists every changed parameter; `up` of a machine that exists refuses naming each (`parameters/zone: the machine was set up with "east" and the Vagrantfile now says "west"; ...`).
It replaces k3s's `ChangedOption`. `kubeconfig_mode` and `kubeconfig_group` are `apply: refuse` until lifecycle phase 2. **Proposed:** another fixed `password` for a service that has booted is refused at `parameters/password` too (before this it was silently ignored); the same password, or none, is accepted.

**The parameters volume.** `<machine>-parameters`: a secret volume (source `plugin:catalog`), the machine its only member, one file per declared parameter (answers and defaults; a value is written exactly, no newline added), mounted at `/mnt/volumes/<machine>-parameters`;
rewritten on every `up` (a file the box no longer declares goes); deleted by `MachineGone` in the real engine and by `DropParameters` in the fake. A volume of that name that a person made is refused naming it, and is never deleted with a machine.
The first-boot request carries `ParametersDir` and `ParameterKeys`; the agent waits for those files too, and the scripts get `WEI_PARAMETERS_DIR` (an entry's own `env` can't set `WEI_PARAMETERS*`). An older agent ignores the two fields and runs the script with no variable: **unproven** (the `service/1` check does not tell).
A multi-line parameter is left out of `connection`'s template words (allowed in a credentials file).

**The Vagrantfile.** `i.parameter "name", "value"`, `from_env: "NAME"` (also `ENV["NAME"]` as the value: the loader's `ENV[]` and `ENV.fetch` return a marked copy, found by `object_id`; a copy, a slice, an interpolation or a `||` default has no mark), `from_file: "path"` with `encoding: "base64"`.
The loader only records; `internal/vagrantcli/parameter_values.go` reads the variable or the file when it maps the Vagrantfile: an unset or empty variable, a file that is not a regular file, is over 4096 bytes or (in text) is not UTF-8, is refused naming the Vagrantfile line (`i.parameter "x"`) and never the content; text loses one trailing line break.
**Proposed:** an empty variable counts as unset (the CLI's `Getenv` can't tell the two apart).

**`wei up`.** `-P MACHINE.NAME=VALUE` (repeatable; `NAME=VALUE` when the Vagrantfile has one machine), `--ask-all`. For each machine about to be made (not one that exists), the CLI reads `GET /box-catalog` and, for a required parameter with no answer, asks on a terminal (three tries, each checked) or, with no terminal,
refuses naming every machine and parameter and the line to add (`i.parameter "zone", "VALUE"` or `up -P db.zone=VALUE`). Secret parameters are never asked for in this version (there is none but `password`). `--ask-all` without a terminal is refused. A refusal of the daemon at `/machines/N/parameters/NAME` is shown at the Vagrantfile's line, or as "given with -P or asked for".
`wei box catalog show` lists the parameters.

**Web.** The launch dialog (`LaunchDialog.tsx`, `lib/launch.ts`) has a **Parameters** group above "More options", built from `Box.parameters`: the title as the label (the name when none), the description as help, the default as the placeholder ("Left empty, it is X"),
a *required* tag, secret parameters skipped, a single-line input unless `multiline: true`. The group is open when any parameter is required, and Launch is disabled while a required answer is missing or any answer is invalid (a status line says which). The pattern and length are checked on blur and on submit with a message that does not repeat the value;
a pattern that JavaScript can't read (RE2's `(?s:...)`) is skipped and the daemon decides. A blank optional answer is not sent. A daemon refusal at `/parameters/NAME` shows under its field. Text from a declaration goes through `plain()`.
The catalog section's rows have **Launch...**: a built box opens the dialog; an entry that is not built opens "Build X, then launch" (**Build and launch**, with the Build dialog's version and type choice), and the launch dialog opens by itself when the box is in the list; a failed build stays in its dialog. **Proposed:** the box a row launches from a built entry is the default version's first built type (else any built box).
The Build dialog and the catalog's facts list show the parameters (`i.parameter`); `service.options` is gone from the page. Machine page: nothing yet. The screenshot is `docs/images/web-ui/launch-parameters.png` (mock entry `catalog/licensed`).

**Not built.** `Machine.parameters` as a read view and its display on the machine page; `secret`, `when: build`, packaged-box declarations, `catalog.max_variants` (phase 3); `apply` other than `refuse`; the web asking for secret parameters.
- Phase 1's proposed decisions accepted by the owner (2026-12-25): parameters only on catalog service entries for now (other entries
  and packaged boxes in later phases); machine names over 52 characters refused when the box declares parameters.
