# Boxes suggest plugins

Asked for on 2027-01-01: boxes carry their "usual" plugin combos. The owner chose the shape: **a box suggests; nothing is turned on by a box.** Status:
**built** for the built-in plugins, in the API, the web UI and the CLI. Every decision below was **taken by default (2027-01-01)** unless it says the owner chose it.

## What it is

| Where | What |
|---|---|
| API | `Box.suggested_plugins` (the effective list), `BoxAdd.suggested_plugins` (at most 8, built-in names), `PUT /boxes/{id}/suggested-plugins` (`BoxSuggestedPlugins`, replaces the list, returns the box), `CatalogEntry.suggested_plugins`. `POST /boxes/{id}/:launch` is **unchanged**. |
| Daemon | `state.Store` keeps `box-plugins.json` (box name to list). `engine.SetBoxSuggestedPlugins`; `ListBoxes` merges. The REST layer checks the names against `Plugins.Shipped()`. |
| Catalog | `suggested_plugins:` in an entry's file (built-in or team): names only, each once, at most 8, none for the image of a plugin. |
| Web | Add a box has a closed **Suggested plugins** group; the box's row and page show the line; the box's page has a **Suggested plugins** card to change it; the launch dialog opens with them ticked. |
| CLI | `wei box add ... --suggest-plugin NAME` (repeatable), `wei box plugins NAME [--suggest X]... [--clear]`, `box list -i` and `--machine-readable` show it. |

## Decisions

1. **A suggestion is a hint to a person, never a grant.** The launch dialog ticks the suggested plugins as if the person had ticked them: each shows its
   manifest and permissions, the button says **Accept and launch**, the person can untick, and what is sent is only what is ticked, with the hash that was
   on the screen. The daemon never reads a suggestion when it launches; `plugins` in the launch request is the only way a plugin is turned on. A box (or
   an AI client that could edit one) therefore can't turn anything on, and a changed manifest is read again, as always. (Owner's choice.)
2. **Stored by the daemon, by box name, not on the image.** A box is an Incus image that may be the person's own (`adoptImage`), and we never change
   Incus objects we didn't create; a property on it would also be shared by every name of the image. `box-plugins.json` in the state directory is keyed by
   the box's name, so all versions and types of a name share one list (the usual combo belongs to the software, not to a build). It goes when the last box
   of the name is removed. A force add with no list keeps the list; with a list, replaces it. A damaged file is logged and read as empty, and a change is
   refused rather than overwrite it.
3. **A person's list replaces the entry's.** For a catalog box the effective list is what a person said if anything was said (an empty list says "none",
   even where the entry suggests), else the entry's. Building the box again does not bring the entry's suggestion back over a person's word. There is no
   "back to the entry's" call yet (see Open).
4. **Built-in plugins only.** The same reasoning as `launch-plugins.md` decision 6: the dialog and the CLI offer built-ins only, so only they can be
   suggested. The REST layer refuses any other name at write time, `400` naming `/suggested_plugins/N` and listing what the daemon ships; a duplicate is
   refused the same way; more than 8 names `/suggested_plugins`; a daemon without a plugin service answers `409 plugins_unavailable` for a non-empty list.
5. **Unavailable is not an error at read time.** A stored or entry suggestion of a plugin this daemon doesn't ship (an older record, a team entry written
   for another build, a daemon without the service) is shown as *unavailable*: in the launch dialog as an informative note ("unavailable and left out of
   this launch"), on the card with `(unavailable)`, and on the box's page as a ticked box to drop it. The launch ignores it.
6. **Gossip's need for certs is offered as today.** A suggestion of `gossip` ticks gossip only; the existing notice offers **Turn on certs too**.
7. **Shipped entries: none.** The field exists in the entry format; no built-in entry sets it. `wei/k3s` and `certs` were considered: certs is the
   authority of HTTPS inspection, which k3s does not need to run, so it is not obviously right. Taken by default (2027-01-01): no built-in suggestion.
8. **`wei up` is unchanged.** A Vagrantfile's `config.wei.plugins` stays the proposal for a project; a box's suggestion is for the launch dialog. `wei up`
   does not read it.
9. **Anyone who may add a box may change its suggestions.** It changes no environment and turns nothing on, so it is not person-only like `plugin enable`.

## Tests

`api/box_suggest_test.go` (contract, decoder refusals), `internal/state/boxplugins_test.go`, `internal/catalog/team_test.go` (entry format),
`internal/engine/incusengine/suggest_test.go` (add, change, restart, force, remove, catalog entry, damaged file, nothing written on the image),
`internal/rest/provision/box_suggest_test.go`, `internal/vagrantcli/box_suggest_test.go`, `web/tests/box-suggestions.test.tsx`,
`web/e2e/box-suggestions.spec.ts` (add a box with suggestions, card, launch pre-ticked, untick, the request), and the fake scenario
`e2e/scenarios/box_suggest.star`.

## Open

- Back to the entry's list for a catalog box (today a person's list, even an empty one, stays until changed).
- Third-party plugins as suggestions, when the launch path takes them (`launch-plugins.md`, Open).
- `wei up` could print a hint when a box it uses suggests plugins.
