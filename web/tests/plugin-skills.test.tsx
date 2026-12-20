import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { PluginSkill } from "../src/api/types";
import { PluginSkillsList } from "../src/components/PluginSkills";
import { ManifestView } from "../src/components/EnvPlugins";
import { fail, renderApp, signIn, stubApi, sync } from "./helpers";

const API = "/wei/1.0";
const skills: PluginSkill[] = [
  {
    name: "hand-off",
    description: "Hand work over with a note.",
    files: [
      { path: "SKILL.md", size_bytes: 1500 },
      { path: "NOTES.md", size_bytes: 600 },
    ],
  },
  { name: "share", description: "Share <b>work</b>‮.", files: [{ path: "SKILL.md", size_bytes: 100 }] },
];
const text = {
  plugin: "gossip",
  name: "hand-off",
  description: "Hand work over with a note.",
  files: [
    { path: "SKILL.md", size_bytes: 40, content: "# Hand off\n<script>alert(1)</script>\nrm -rf /\n" },
    { path: "NOTES.md", size_bytes: 3, content: "n\n" },
  ],
};

describe("the skills of a plugin", () => {
  it("lists each by name and description, folded, with the words of the review", async () => {
    await signIn();
    stubApi();
    renderApp(() => <PluginSkillsList plugin="gossip" skills={skills} />);
    const list = await screen.findByTestId("plugin-skills");
    expect(list.textContent).toContain("Gives your machines' coding agents these instructions");
    const items = within(list).getAllByTestId("plugin-skill");
    expect(items).toHaveLength(2);
    expect(items[0]!.textContent).toContain("hand-off: Hand work over with a note.");
    expect(items[0]!.textContent).toContain("2 files, 2.1 KiB");
    expect(items[1]!.textContent).toContain("1 file, 100 B");
    // Text, not markup, and the direction character is gone.
    expect(items[1]!.querySelector("b")).toBeNull();
    expect(items[1]!.textContent).not.toContain("‮");
    expect(within(list).queryByText(/publisher's claims/)).toBeNull();
  });

  it("reads nothing until one is opened, then shows every file as text", async () => {
    await signIn();
    const calls = stubApi((url) => (url === `${API}/plugins/gossip/skills/hand-off` ? sync(text) : undefined));
    renderApp(() => <PluginSkillsList plugin="gossip" skills={skills} />);
    const list = await screen.findByTestId("plugin-skills");
    expect(calls.filter((c) => c.url.includes("/skills/"))).toHaveLength(0);
    await userEvent.click(within(within(list).getAllByTestId("plugin-skill")[0]!).getByTestId("plugin-skill-summary"));
    const files = await waitFor(() => {
      const f = within(list).getAllByTestId("plugin-skill-file");
      expect(f).toHaveLength(2);
      return f;
    });
    expect(files[0]!.textContent).toContain("SKILL.md");
    const body = within(files[0]!).getByTestId("plugin-skill-text");
    expect(body.textContent).toContain("<script>alert(1)</script>");
    expect(body.querySelector("script")).toBeNull();
    expect(calls.filter((c) => c.url.includes("/skills/"))).toHaveLength(1);
  });

  it("reads a stored package's skill by its digest, and says what the publisher claims", async () => {
    await signIn();
    const digest = "ab".repeat(32);
    const calls = stubApi((url) =>
      url === `${API}/plugins/pgbackup/skills/hand-off?package=${digest}`
        ? sync({ ...text, plugin: "pgbackup" })
        : undefined,
    );
    renderApp(() => <PluginSkillsList plugin="pgbackup" skills={skills} digest={digest} claimed />);
    const list = await screen.findByTestId("plugin-skills");
    expect(list.textContent).toContain("publisher's claims");
    await userEvent.click(within(within(list).getAllByTestId("plugin-skill")[0]!).getByTestId("plugin-skill-summary"));
    await waitFor(() => expect(within(list).getAllByTestId("plugin-skill-file")).toHaveLength(2));
    expect(calls.some((c) => c.url.includes(`package=${digest}`))).toBe(true);
  });

  it("says when the text could not be read, and draws nothing for a plugin without skills", async () => {
    await signIn();
    stubApi(() => fail(404, "no such skill"));
    const { unmount } = renderApp(() => <PluginSkillsList plugin="gossip" skills={skills} />);
    const list = await screen.findByTestId("plugin-skills");
    await userEvent.click(within(within(list).getAllByTestId("plugin-skill")[0]!).getByTestId("plugin-skill-summary"));
    expect((await within(list).findByTestId("plugin-skill-error")).textContent).toContain("no such skill");
    unmount();
    renderApp(() => <PluginSkillsList plugin="gossip" skills={[]} />);
    expect(screen.queryByTestId("plugin-skills")).toBeNull();
  });
});

describe("the manifest view", () => {
  it("lists the skills under what the plugin may do, and not when there are none", async () => {
    await signIn();
    stubApi();
    const m = {
      hash: "h",
      memory_mib: 64,
      cpus: 1,
      image: { kind: "embedded", needs_programs: [] },
      volumes: [],
      egress: [],
      callbacks: [],
      permissions: [],
      endpoints: [],
    };
    const { unmount } = renderApp(() => (
      <ManifestView plugin={{ name: "gossip", manifest: { ...m, skills } as never }} />
    ));
    expect((await screen.findAllByTestId("plugin-skill")).length).toBe(2);
    expect(document.body.textContent).toContain("Gives your machines' coding agents these instructions");
    unmount();
    renderApp(() => <ManifestView plugin={{ name: "gossip", manifest: m as never }} />);
    expect(screen.queryByTestId("plugin-skills")).toBeNull();
  });
});
