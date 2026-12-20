import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { PluginPackage, PluginPolicy, PluginSignature, PluginTrustKey } from "../src/api/types";
import { PluginReviewDialog, SignerLine, addressProblem, reviewOfPackage } from "../src/components/PluginPackages";
import { TrustList } from "../src/components/PluginTrust";
import { SourceBadge } from "../src/components/PluginSource";
import { signerBadge, signerHeadline, signerKey, sourceOfPackage } from "../src/lib/plugins";
import { renderApp, signIn, stubApi, sync, fail, type Handler } from "./helpers";

// Who signed a package: the words of the review, the badge, and the trust list. The key's comment, the name a person gave a key and a publisher's
// words are text; a key nobody listed is said to count for nothing.

const API = "/wei/1.0";
const FPR = "SHA256:Zk2c9yH0m3QfR1b7nWJxv4oLdE8pTuA5sG6iXqYh1aU";
const trusted: PluginSignature = {
  state: "trusted",
  fingerprint: FPR,
  key_type: "ssh-ed25519",
  name: "acme",
  comment: "acme release key",
};
const unknown: PluginSignature = {
  state: "unknown",
  fingerprint: FPR,
  key_type: "ssh-ed25519",
};

describe("the words about a signature", () => {
  it("names a trusted key by the person's name and says nobody vouches for another", () => {
    expect(signerHeadline(trusted)).toBe("Signed by acme (a key on your trust list)");
    expect(signerHeadline(unknown)).toBe("Signed by a key that is not on your trust list");
    expect(signerHeadline({ state: "none" })).toBe("Not signed");
    expect(signerHeadline(undefined)).toBe("Not signed");
    expect(signerKey(trusted)).toBe(`ssh-ed25519 ${FPR}`);
    expect(signerKey({ state: "none" })).toBe("");
    expect(signerBadge(trusted)).toBe("signed by acme");
    expect(signerBadge(unknown)).toBe("signed by an unlisted key");
    expect(signerBadge({ state: "none" })).toBe("");
  });

  it("cleans the name and the comment: direction changes and controls never reach the page", () => {
    expect(signerHeadline({ ...trusted, name: "ac‮me\u0007" })).toBe("Signed by ac�me� (a key on your trust list)");
  });

  it("puts the signature in the source of a package, and the fingerprint in signed_by only for a trusted key", () => {
    const p = { digest: "d", version: "1", publisher: "Acme" };
    expect(sourceOfPackage({ ...p, signature: trusted })).toMatchObject({
      signature: trusted,
      signed_by: FPR,
    });
    expect(sourceOfPackage({ ...p, signature: unknown }).signed_by).toBeUndefined();
    expect(sourceOfPackage(p).signature).toBeUndefined();
  });

  it("takes an https address and nothing else", () => {
    expect(addressProblem("")).toBeUndefined();
    expect(addressProblem("https://plugins.example.com/p.weiplugin")).toBeUndefined();
    expect(addressProblem("http://plugins.example.com/p.weiplugin")).toMatch(/https/);
    expect(addressProblem("file:///etc/passwd")).toMatch(/https/);
    expect(addressProblem("https://u:p@plugins.example.com/x")).toMatch(/user name/);
    expect(addressProblem("plugins")).toMatch(/not an address/);
  });
});

describe("the signer in a review", () => {
  const base = {
    digest: "ab".repeat(32),
    size: 100,
    local_name: "pgbackup",
    name: "pgbackup",
    version: "1.2.0",
    publisher: "Acme Ltd",
    title: "Backups",
    description: "Dumps.",
    architecture: "amd64",
    staged_at: "2026-12-29T10:00:00Z",
    manifest: {
      hash: "h",
      memory_mib: 64,
      cpus: 1,
      image: { kind: "package", needs_programs: [] },
      volumes: [],
      endpoints: [],
      callbacks: [],
      egress: [],
      permissions: [],
      health_endpoint: "",
      needs: [],
    },
    review: {
      statements: [],
      not_allowed: "",
      disk_limit: "enforced",
      elevated: false,
      limits: {
        memory_mib: 64,
        cpus: 1,
        processes: 64,
        volume_bytes: 1 << 20,
        root_disk_mib: 256,
      },
      serves_machines: false,
    },
    enabled_in: [],
    signature: { state: "none" },
  } as unknown as PluginPackage;

  for (const [what, sig, want, lack] of [
    ["trusted", trusted, ["Signed by acme", FPR, "key comment: acme release key"], ["counts for no more"]],
    ["unlisted", unknown, ["not on your trust list", FPR, "counts for no more than no signature"], ["key comment"]],
    ["unsigned", { state: "none" } as PluginSignature, ["Not signed", "only a claim"], [FPR]],
  ] as const) {
    it(`says so for a package that is ${what}`, async () => {
      await signIn();
      stubApi();
      renderApp(() => (
        <PluginReviewDialog env="shop" data={reviewOfPackage({ ...base, signature: sig })} open onClose={() => {}} />
      ));
      const line = await screen.findByTestId("review-signer");
      expect(line.getAttribute("data-signature")).toBe(sig.state);
      for (const w of want) expect(line.textContent).toContain(w);
      for (const w of lack) expect(line.textContent).not.toContain(w);
    });
  }

  it("shows the key's comment as text, with nothing in it made into markup", () => {
    const r = renderApp(() => <SignerLine signature={{ ...trusted, comment: "<b>boss</b>‮" }} />);
    expect(r.container.querySelector("b")).toBeNull();
    expect(r.container.textContent).toContain("<b>boss</b>");
    expect(r.container.textContent).not.toContain("‮");
  });

  it("puts who signed beside the source badge in a list", () => {
    const r = renderApp(() => (
      <SourceBadge
        source={sourceOfPackage({
          ...base,
          digest: base.digest,
          signature: trusted,
        })}
      />
    ));
    expect(within(r.container).getByTestId("plugin-signer").textContent).toBe("signed by acme");
    expect(within(r.container).getByTestId("plugin-publisher").textContent).toBe("Acme Ltd (claimed)");
  });
});

describe("the trust list", () => {
  const policy = {
    mode: "any",
    sources: ["file"],
    require_signature: false,
    url_allow: [],
    allow: [],
  } as unknown as PluginPolicy;
  const key = (name: string): PluginTrustKey => ({
    id: "a".repeat(64),
    name,
    fingerprint: FPR,
    key_type: "ssh-ed25519",
    comment: "acme release key",
    key: "ssh-ed25519 AAAA",
    added_at: "2026-12-29T10:00:00Z",
  });

  it("lists the keys as text, adds one under a name and removes one", async () => {
    await signIn();
    let list: PluginTrustKey[] = [key("acme‮")];
    const sent: unknown[] = [];
    const handlers: Handler[] = [
      (url) => (url === `${API}/config/plugins` ? sync(policy) : undefined),
      (url, init) => {
        if (url === `${API}/plugin-trust` && (init.method ?? "GET") === "GET") return sync(list);
        if (url === `${API}/plugin-trust` && init.method === "POST") {
          const b = JSON.parse(String(init.body));
          sent.push(b);
          if (b.name === "twice")
            return fail(409, "listed", {
              code: "trust_key_exists",
              fields: [{ pointer: "/key", reason: "this key is on the list" }],
            });
          list = [...list, { ...key(b.name), id: "b".repeat(64) }];
          return sync(list.at(-1), 201);
        }
        if (url === `${API}/plugin-trust/${"a".repeat(64)}` && init.method === "DELETE") {
          list = list.filter((x) => x.id !== "a".repeat(64));
          return sync({});
        }
        return undefined;
      },
    ];
    const calls = stubApi(...handlers);
    const user = userEvent.setup();
    renderApp(() => <TrustList />);
    const row = await screen.findByTestId("trust-row");
    expect(within(row).getByTestId("trust-row-name").textContent).toBe("acme�");
    expect(within(row).getByTestId("trust-row-fingerprint").textContent).toContain(FPR);
    expect(within(row).getByTestId("trust-row-comment").textContent).toBe("acme release key");

    // adding: a line that is not a key is told so before anything is sent; a refusal names its field
    await user.click(screen.getByTestId("trust-add"));
    const dlg = await screen.findByRole("dialog");
    await user.type(within(dlg).getByTestId("trust-name"), "twice");
    await user.type(within(dlg).getByTestId("trust-key"), "not a key");
    expect(within(dlg).getByTestId("trust-key-error").textContent).toMatch(/not an OpenSSH public key/);
    await user.clear(within(dlg).getByTestId("trust-key"));
    await user.type(within(dlg).getByTestId("trust-key"), "ssh-ed25519 AAAAC3Nza first");
    await user.click(within(dlg).getByRole("button", { name: "Trust this key" }));
    await waitFor(() =>
      expect(within(dlg).getByTestId("trust-key-error").textContent).toContain("this key is on the list"),
    );
    await user.clear(within(dlg).getByTestId("trust-name"));
    await user.type(within(dlg).getByTestId("trust-name"), "rival");
    await user.click(within(dlg).getByRole("button", { name: "Trust this key" }));
    await waitFor(() => expect(screen.getAllByTestId("trust-row").length).toBe(2));
    expect(sent.at(-1)).toEqual({
      name: "rival",
      key: "ssh-ed25519 AAAAC3Nza first",
    });

    // removing: asks, and takes the key off
    await user.click(
      within(screen.getAllByTestId("trust-row")[0]!).getByRole("button", {
        name: /Remove/,
        hidden: true,
      }),
    );
    const rm = await screen.findByRole("dialog");
    await user.click(within(rm).getByRole("button", { name: "Stop trusting" }));
    await waitFor(() => expect(screen.getAllByTestId("trust-row").length).toBe(1));
    expect(calls.some((c) => c.init.method === "DELETE")).toBe(true);
  });

  it("is not shown while third-party plugins are off", async () => {
    await signIn();
    stubApi((url) => (url === `${API}/config/plugins` ? sync({ ...policy, mode: "off" }) : undefined));
    renderApp(() => <TrustList />);
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByTestId("plugin-trust")).toBeNull();
  });
});
