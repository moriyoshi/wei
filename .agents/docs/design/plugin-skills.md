# Agent skills from plugins

Status: built (2027-01-01). The owner decided on 2027-01-01 that skills are a **generic feature of the plugin facility**; Gossip's three workflow skills are the
first user. What a person reads: [docs/plugins.md](../../../docs/plugins.md#skills-for-coding-agents), [docs/plugin-authors.md](../../../docs/plugin-authors.md#skills) and
[docs/guest-agent.md](../../../docs/guest-agent.md#agent-skills-from-plugins). This note holds what only the people who change the code need.

## The line

A plugin package may carry skills: folders `skills/<name>/` with a `SKILL.md` (front matter `name` and `description`) and plain text files. The manifest
lists the names (`skills:`). The daemon reads them from the package (Gossip: from its own binary, `//go:embed`), checks them, shows them in the review,
and gives them to every machine of the environment, read-only, while the plugin is on. The running plugin never sees, writes or is asked about them.

## Decisions taken by default (2027-01-01)

The brief fixed the line above and the delivery (daemon-owned read-only volume, `/usr/share/wei/skills/<plugin>/`, written again on upgrade, removed on
turn-off, new machines too). These were left open and are taken by default; change them with a round, not by a quiet edit.

1. **One config volume for each skill, not one for each plugin.** The config volume's projection (the guest agent's Kubernetes-style layout) holds flat
   keys, one file each; it can't nest. A volume for a plugin would need `<skill>/<file>` keys. Nesting in the projector was the other way and was rejected as
   a change of the file layout every config volume has. So the volume is `wei-skills-<plugin>-<skill>` (source `plugin:<plugin>`, kind `config`, a pattern
   member `*` read-only, so a machine made later gets it by the same reconcile pass as any other member), mounted at `/usr/share/wei/skills/<plugin>/<skill>`.
   The agent's `skills link` links `<plugin>/<skill>` folders.
2. **A skill folder is flat**: `SKILL.md` and sibling files, no sub-folders (the same reason). Limits: 8 skills, 16 files each, 64 KiB a file, 256 KiB in
   all, names of 24 characters at most (`wei-skills-<plugin>-<skill>` must be a valid volume name next to a plugin name of 24).
3. **`/usr` is a system folder for volumes** (`api.CheckVolumePath`, the agent's `checkMountPath`), so the agent has one narrow exception: exactly
   `/usr/share/wei/skills/<plugin>/<skill>` with plain names. A person can't ask for it: the daemon sets the path on its own record
   (`effectiveFor`), and `CheckVolumePath` is unchanged (a test keeps a person's volume out of `/usr`). Windows machines get
   `C:\ProgramData\wei\skills\<plugin>\<skill>`; `wei-agent skills link` is Unix only and refuses on Windows.
4. **Skills volumes don't count toward the limit of 32 volumes** (`envRec.counted()`), or a plugin with eight skills would eat a quarter of a person's volumes.
5. **They are the plugin's, not the person's.** Listed with source `plugin:<name>`; the prefix `wei-skills-` is reserved (a person can't make a volume
   of the name); `guardPlugin` refuses a person's delete, patch, member change and snapshot while the plugin is on, with a message that names the skill;
   `ListPluginVolumes` leaves them out (it is the list of plugin *data* volumes). Turning the plugin off removes them with `RemovePluginSkills`.
6. **Accepting the manifest accepts the skills.** The TODO said a third party's skills are "refused at review unless the person accepts them"; the review
   already is the acceptance, and a second step would be a second hash. The manifest hash covers the skills' metadata including each file's SHA-256, so the
   accepted hash is the accepted text, and `Compare` (the update diff) lists `/skills/<name>` as **widening** when a skill is added or changed.
7. **The text is read by the daemon from the package, kept in the index for a restart.** `pkgfile.Scan` accepts `skills/<name>/<file>` regular files
   only: no execute or set-id bit, no link, no deeper path, per-file and total limits, and the sums go into the signed payload. `packages.json` keeps the
   text, so a restart makes the plugin again without opening the package. For Gossip the text is embedded; `plugin.Plugin.Skills` holds it.
8. **Reading a skill in full** is `GET /plugins/{plugin}/skills/{skill}` (`?package=DIGEST` for a package that is stored but not on, the review of a
   package). It is an optional interface of the plugins service in the REST layer, so fakes of `Plugins` keep compiling.
9. **`wei-agent skills link|unlink` needs `-repo` or `-home`** (exit 2 otherwise): no default place, so a bare `link` can never write into a home folder
   by surprise. It prunes its own dangling links (a plugin that was turned off), and nothing else. A link is "ours" when its target is below the skills root.
10. **`gossip setup -repo DIR` calls `LinkSkillsInRepo` only after a successful setup**, parsing `-repo` from its own arguments; the TRUST step of
    setup is untouched.
11. **The hand-off convention** (Gossip's third skill): a branch `handoff/<topic>` whose newest commit holds `HANDOFF.md` (done, left, decisions and traps,
    how to check). It is a convention of the skill, not of the plugin: Gossip stores a branch like any other.
12. **A skills sync is a pass of the plugin service**, not a call from the plugin: `syncSkills` runs at the start of each `step` and at the end of
    `Set`, cached by `skillsKey` (the hash of the skills), so a pass with no change does nothing; a failure is logged once and tried again at the next pass and
    never fails the plugin. `disable` calls `RemovePluginSkills` itself and fails the turn-off if it can't.

## Where it is

| What | Where |
|---|---|
| Rules, hash, view, diff | `internal/plugin/manifest/skills.go`, `manifest.go`, `thirdparty.go`, `pack.go`, `diff.go` |
| Package reader | `internal/plugin/pkgfile/read.go` (`Contents.Skills`) |
| Index and registry | `internal/plugin/packages.go`, `registry.go` |
| Sync, `SkillText` | `internal/plugin/skills.go`, `service.go`, `manage.go` |
| The volumes | `internal/volumes/skills.go`, `plugin.go` (guard, reserved name), `service.go` (`Skill` on the record), `project.go` |
| Agent: projection path | `internal/agent/guest/volumes_project.go` (`isSkillsPath`) |
| Agent: command | `internal/agent/guest/skills_cmd.go`, `gossip_cmd.go`, `cmd/wei-agent/main.go` |
| Gossip's skills | `internal/plugin/gossip/skills/*/SKILL.md`, `skills.go` |
| API | `api/openapi.yaml` (`PluginSkill*`, `getPluginSkill`), `api/plugin.go`, `internal/rest/provision/plugins.go`, `client/plugins.go` |
| CLI | `internal/vagrantcli/cmd_plugin.go` (`plugin skill`, review lines), `cmd_plugin_pkg.go` |
| Web | `web/src/components/PluginSkills.tsx` in `EnvPlugins.tsx` (manifest view, card) and `PluginPackages.tsx` (review dialog) |

## What is not done

- A Windows machine has the folders but no link command (symbolic links need a privilege there).
- No sub-folders in a skill (decision 2). A skill that needs a tree has to flatten it.
- Skills of a plugin that is on in an environment with no machine are written when the first machine appears (the volume exists; the agents project it).
- `wei-agent skills link` does not put the links in `.gitignore`; the guest-agent page says so.
