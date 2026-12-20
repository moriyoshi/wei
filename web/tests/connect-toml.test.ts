import { spawnSync } from "node:child_process";
import { describe, expect, it } from "vitest";
import {
  codexHttpToml,
  codexStdio,
  codexToml,
  localArgv,
  museHttpJson,
  museJson,
  museStdio,
  TOKEN_PLACEHOLDER,
  tokenEnvCommand,
  tomlArray,
  tomlString,
  wslArgv,
} from "../src/lib/connect";
import { ch, psWords, shWords } from "./connect-helpers";

// A real TOML parser as the judge: Python's tomllib (3.11 and later), when there is one.
const py = spawnSync("python3", ["-I", "-c", "import tomllib"]).status === 0;
const parseToml = (text: string): unknown => {
  const r = spawnSync(
    "python3",
    ["-I", "-c", "import sys, json, tomllib; print(json.dumps(tomllib.loads(sys.stdin.read())))"],
    { input: text, encoding: "utf8" },
  );
  if (r.status !== 0) throw new Error(`not TOML: ${r.stderr}\n${text}`);
  return JSON.parse(r.stdout);
};

// The same rules read by hand (TOML 1.0 basic strings), so that the tests also run without Python.
function tomlUnquote(q: string): string {
  if (q.length < 2 || !q.startsWith('"') || !q.endsWith('"')) throw new Error(`not a basic string: ${q}`);
  const body = q.slice(1, -1);
  let out = "";
  for (let i = 0; i < body.length; i++) {
    const c = body[i]!;
    const n = c.charCodeAt(0);
    if (c === '"') throw new Error(`an unescaped quote in ${q}`);
    if ((n < 0x20 && c !== "\t") || n === 0x7f) throw new Error(`a raw control character in ${q}`);
    if (c !== "\\") {
      out += c;
      continue;
    }
    const e = body[++i]!;
    const simple: Record<string, string> = { b: "\b", t: "\t", n: "\n", f: "\f", r: "\r", '"': '"', "\\": "\\" };
    if (e in simple) out += simple[e];
    else if (e === "u") {
      out += String.fromCodePoint(parseInt(body.slice(i + 1, i + 5), 16));
      i += 4;
    } else throw new Error(`a bad escape \\${e} in ${q}`);
  }
  return out;
}

const asText = (w: string) => w.replace(/[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/g, "�");

const nasty = [
  "plain",
  "My Distro",
  'a"b',
  "a\\b",
  "\\",
  '"',
  '\\"',
  "a'b",
  "tab\there",
  "line\nbreak",
  "cr\rhere",
  ch(0),
  ch(1, 2, 3),
  ch(7),
  ch(8),
  ch(0xc),
  ch(0x1b) + "[31m",
  ch(0x7f),
  ch(0x85),
  ch(0x2028),
  ch(0x2029),
  ch(0x202e) + "x",
  ch(0x200b),
  ch(0xfeff),
  "ünï",
  "日本語",
  "😀",
  ch(0xd83d),
  ch(0xde00),
  "x" + ch(0xd800) + "y",
  '"""',
  "'''",
  "[x]",
  "a = 1",
  "# c",
  "$env:X",
  "${VAR}",
  "",
];

describe("TOML quoting", () => {
  it.each(nasty)("reads back as the same text by the TOML 1.0 rules: %j", (w) => {
    const q = tomlString(w);
    expect(tomlUnquote(q)).toBe(asText(w));
    expect(q).not.toMatch(/[\u0000-\u0008\u000a-\u001f\u007f]/);
  });
  it.skipIf(!py)("is read by a real TOML parser as the same text, inside a whole file", () => {
    for (const w of nasty) {
      const doc = codexToml(["wsl.exe", "-d", w, "--", "wei", "mcp"]);
      expect(parseToml(doc), JSON.stringify(w)).toEqual({
        mcp_servers: { wei: { command: "wsl.exe", args: ["-d", asText(w), "--", "wei", "mcp"] } },
      });
    }
  });
  it("makes arrays and the files of Codex", () => {
    expect(tomlArray([])).toBe("[]");
    expect(tomlArray(["a", 'b"c'])).toBe('["a", "b\\"c"]');
    expect(codexToml(localArgv())).toBe('[mcp_servers.wei]\ncommand = "wei"\nargs = ["mcp"]');
    expect(codexHttpToml("http://127.0.0.1:8460/mcp")).toBe(
      '[mcp_servers.wei]\nurl = "http://127.0.0.1:8460/mcp"\nbearer_token_env_var = "WEI_TOKEN"',
    );
    if (py)
      expect(parseToml(codexHttpToml("http://127.0.0.1:8460/mcp"))).toEqual({
        mcp_servers: { wei: { url: "http://127.0.0.1:8460/mcp", bearer_token_env_var: "WEI_TOKEN" } },
      });
  });
  it("never puts a token in a file for Codex", () => {
    expect(codexHttpToml("http://x/mcp")).not.toMatch(/ipm_|Bearer/);
  });
});

describe("Codex and Muse Code", () => {
  it("are told the program like the others", () => {
    expect(codexStdio(localArgv(), "sh")).toBe("codex mcp add wei -- wei mcp");
    expect(codexStdio(wslArgv("Ubuntu"), "powershell")).toBe("codex mcp add wei -- wsl.exe -d Ubuntu -- wei mcp");
    expect(museStdio(localArgv(), "sh")).toBe("muse mcp add wei --user -- wei mcp");
    expect(museStdio(wslArgv("Ubuntu"), "powershell")).toBe("muse mcp add wei --user -- wsl.exe -d Ubuntu -- wei mcp");
  });
  it("keep a hostile distribution name as one word", () => {
    const evil = "a'b\"c; $(id) `x` " + ch(0x2019);
    const argv = wslArgv(evil);
    for (const f of [codexStdio, museStdio]) {
      expect(psWords(f(argv, "powershell")).slice(-argv.length)).toEqual(argv);
      expect(shWords(f(argv, "sh")).slice(-argv.length)).toEqual(argv);
    }
  });
  it("sets the token for Codex in the shell, always quoted for PowerShell", () => {
    expect(tokenEnvCommand("sh")).toBe("export WEI_TOKEN=ipm_PASTE_THE_TOKEN_HERE");
    expect(tokenEnvCommand("powershell")).toBe("$env:WEI_TOKEN = 'ipm_PASTE_THE_TOKEN_HERE'");
  });
  it("gives Muse Code a file with schema_version 1, in the field names of Meta's pages", () => {
    const name = 'a"b\\c';
    expect(JSON.parse(museJson(wslArgv(name)))).toEqual({
      schema_version: 1,
      mcp_servers: { wei: { transport: "stdio", command: "wsl.exe", args: ["-d", name, "--", "wei", "mcp"] } },
    });
    expect(JSON.parse(museHttpJson("http://127.0.0.1:8460/mcp"))).toEqual({
      schema_version: 1,
      mcp_servers: {
        wei: {
          transport: "streamable_http",
          url: "http://127.0.0.1:8460/mcp",
          headers: { Authorization: `Bearer ${TOKEN_PLACEHOLDER}` },
        },
      },
    });
  });
});
