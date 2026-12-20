import { describe, expect, it } from "vitest";
import {
  canonicalFiles,
  canonicalLines,
  claudeCodeHttp,
  claudeCodeStdio,
  cursorHttpJson,
  desktopJson,
  distributionProblem,
  isLoopbackHost,
  localArgv,
  mcpUrl,
  onWindows,
  portOf,
  quotePs,
  quoteSh,
  tokenCreateCommand,
  tokenNameProblem,
  tokenProblem,
  TOKEN_PLACEHOLDER,
  tunnelCommand,
  vscodeHttpJson,
  vscodeJson,
  wslArgv,
} from "../src/lib/connect";

import { ch, psWords, shWords } from "./connect-helpers";

const nasty = [
  "plain",
  "My Distro",
  "it's",
  "it''s",
  `a"b`,
  "a$(id)b",
  "a`id`b",
  "a;b",
  "a&b|c",
  "a\\b",
  "~",
  "=x",
  "-x",
  "*",
  "a b'c d",
  "'",
  "''",
  "",
  ch(0x2018) + "x" + ch(0x2019),
  "x" + ch(0x201a) + ch(0x201b),
  "ünï",
  "日本語",
  "a#b",
  "!x",
  "%PATH%",
  "$env:USERPROFILE",
  "{x}",
  "@(1)",
  "a,b",
];

describe("quoting", () => {
  it("leaves plain words as they are and quotes the rest", () => {
    expect(quoteSh("wei")).toBe("wei");
    expect(quoteSh("30d")).toBe("30d");
    expect(quoteSh("*")).toBe("'*'");
    expect(quoteSh("")).toBe("''");
    expect(quoteSh("it's")).toBe(`'it'\\''s'`);
    expect(quoteSh("=x")).toBe("'=x'");
    expect(quotePs("it's")).toBe("'it''s'");
    expect(quotePs("My Distro")).toBe("'My Distro'");
    expect(quotePs(ch(0x2019))).toBe("'" + ch(0x2019, 0x2019) + "'");
  });
  it.each(nasty)("gives the word back through sh: %j", (w) => {
    expect(shWords(quoteSh(w))).toEqual([w]);
  });
  it.each(nasty)("gives the word back through PowerShell, curly quotes included: %j", (w) => {
    expect(psWords(quotePs(w))).toEqual([w]);
  });
  it("keeps a whole line's words apart", () => {
    const argv = wslArgv("a'b c");
    expect(shWords(claudeCodeStdio(argv, "sh"))).toEqual(["claude", "mcp", "add", "wei", "--", ...argv]);
    expect(psWords(claudeCodeStdio(argv, "powershell"))).toEqual(["claude", "mcp", "add", "wei", "--", ...argv]);
  });
});

describe("what a person types", () => {
  it("refuses hidden characters, a name that is too long, and an option for a distribution", () => {
    for (const bad of [
      "a\nb",
      "a\rb",
      "a" + ch(0) + "b",
      "a" + ch(0x202e) + "b",
      "a" + ch(0x200b) + "b",
      "a" + ch(0x85) + "b",
      "a" + ch(0x2028) + "b",
    ]) {
      expect(distributionProblem(bad), JSON.stringify(bad)).toBeTruthy();
      expect(tokenNameProblem(bad), JSON.stringify(bad)).toBeTruthy();
    }
    expect(distributionProblem("-d")).toMatch(/option/);
    expect(distributionProblem("")).toBeUndefined();
    expect(distributionProblem("Ubuntu-24.04")).toBeUndefined();
    expect(distributionProblem(" Ubuntu")).toBeTruthy();
    expect(tokenNameProblem("x".repeat(64))).toBeUndefined();
    expect(tokenNameProblem("x".repeat(65))).toBeTruthy();
    expect(tokenNameProblem("é".repeat(64))).toBeUndefined();
    expect(tokenNameProblem("日".repeat(65))).toBeTruthy();
  });
});

describe("the program", () => {
  it("is `wei mcp` on this computer and through wsl.exe from Windows", () => {
    expect(localArgv()).toEqual(["wei", "mcp"]);
    expect(wslArgv("Ubuntu")).toEqual(["wsl.exe", "-d", "Ubuntu", "--", "wei", "mcp"]);
    expect(wslArgv("")).toEqual(["wsl.exe", "--", "wei", "mcp"]);
    expect(claudeCodeStdio(localArgv(), "sh")).toBe("claude mcp add wei -- wei mcp");
    expect(claudeCodeStdio(wslArgv("Ubuntu"), "powershell")).toBe("claude mcp add wei -- wsl.exe -d Ubuntu -- wei mcp");
  });
});

describe("the token command", () => {
  const base = {
    environments: ["shop", "api"],
    allow: ["terminal", "screen"] as const,
    expires: "30d",
    name: "laptop",
  };
  it("is built from the choices", () => {
    expect(tokenCreateCommand({ ...base, allow: [...base.allow] })).toBe(
      "wei mcp token create --environment shop --environment api --allow terminal,screen --expires 30d --name laptop",
    );
    expect(
      tokenCreateCommand({ environments: ["*", "shop"], allow: ["screen", "terminal"], expires: "1d", name: "" }),
    ).toBe("wei mcp token create --environment '*' --allow terminal,screen --expires 1d");
  });
  it("puts observation in the command, after terminal and screen, and it alone is enough", () => {
    expect(
      tokenCreateCommand({ environments: ["shop"], allow: ["observe", "terminal"], expires: "7d", name: "" }),
    ).toBe("wei mcp token create --environment shop --allow terminal,observe --expires 7d");
    expect(
      tokenCreateCommand({ environments: ["shop"], allow: ["observe", "screen", "terminal"], expires: "7d", name: "" }),
    ).toContain("--allow terminal,screen,observe ");
    expect(tokenProblem({ environments: ["shop"], allow: ["observe"], expires: "7d", name: "" })).toBeUndefined();
  });
  it("quotes names, and keeps a name that starts with a dash a value", () => {
    const hostile = `x'; touch /tmp/p #$(id)`;
    const c = tokenCreateCommand({
      environments: [hostile],
      allow: ["terminal"],
      expires: "7d",
      name: "--allow=screen",
    });
    expect(shWords(c)).toEqual([
      "wei",
      "mcp",
      "token",
      "create",
      "--environment",
      hostile,
      "--allow",
      "terminal",
      "--expires",
      "7d",
      "--name=--allow=screen",
    ]);
  });
  it("says why it can't be built", () => {
    expect(tokenProblem({ ...base, environments: [], allow: [...base.allow] })).toMatch(/environment/);
    expect(tokenProblem({ ...base, allow: [] })).toMatch(/terminals, screens/);
    expect(tokenProblem({ ...base, allow: ["terminal"], expires: "1000d" })).toMatch(/how long/);
    expect(tokenProblem({ ...base, allow: ["terminal"], name: "a\nb" })).toBeTruthy();
    expect(tokenProblem({ ...base, allow: ["terminal"] })).toBeUndefined();
  });
});

describe("the address", () => {
  it("comes from where the page was opened, and knows loopback", () => {
    expect(mcpUrl({ protocol: "http:", host: "127.0.0.1:8460" })).toBe("http://127.0.0.1:8460/mcp");
    expect(portOf({ protocol: "http:", port: "" })).toBe("80");
    expect(portOf({ protocol: "http:", port: "8460" })).toBe("8460");
    for (const h of ["127.0.0.1", "localhost", "LOCALHOST", "[::1]", "::1", "127.1.2.3"])
      expect(isLoopbackHost(h), h).toBe(true);
    for (const h of ["example.com", "10.0.0.5", "127.0.0.1.example.com", "localhost.example"])
      expect(isLoopbackHost(h), h).toBe(false);
    expect(tunnelCommand("8460")).toBe("ssh -N -L 8460:127.0.0.1:8460 USER@HOST");
    expect(onWindows("Mozilla/5.0 (Windows NT 10.0; Win64; x64)")).toBe(true);
    expect(onWindows("Mozilla/5.0 (X11; Linux x86_64)")).toBe(false);
  });
});

describe("files", () => {
  it("are JSON that gives every name back", () => {
    const argv = wslArgv(`a"b\\c\n${ch(0x2028)}'`);
    expect(JSON.parse(desktopJson(argv)).mcpServers["wei"]).toEqual({ command: "wsl.exe", args: argv.slice(1) });
    expect(JSON.parse(vscodeJson(argv)).servers["wei"]).toEqual({
      type: "stdio",
      command: "wsl.exe",
      args: argv.slice(1),
    });
  });
  it("never hold a token: a placeholder, or a prompt in VS Code", () => {
    const url = "http://127.0.0.1:8460/mcp";
    expect(JSON.parse(cursorHttpJson(url)).mcpServers["wei"]).toEqual({
      url,
      headers: { Authorization: `Bearer ${TOKEN_PLACEHOLDER}` },
    });
    const v = JSON.parse(vscodeHttpJson(url));
    expect(v.inputs[0]).toMatchObject({ type: "promptString", password: true });
    expect(v.servers["wei"]).toEqual({
      type: "http",
      url,
      headers: { Authorization: `Bearer \${input:${v.inputs[0].id}}` },
    });
    expect(claudeCodeHttp(url, "sh")).toBe(
      "claude mcp add --transport http wei http://127.0.0.1:8460/mcp --header 'Authorization: Bearer " +
        TOKEN_PLACEHOLDER +
        "'",
    );
    expect(psWords(claudeCodeHttp(url, "powershell")).at(-1)).toBe(`Authorization: Bearer ${TOKEN_PLACEHOLDER}`);
  });
});

describe("canonical examples", () => {
  it("are all non-empty", () => {
    const all = [...canonicalLines(), ...canonicalFiles()].map((x) => x.text);
    expect(all.every((t) => t.length > 0)).toBe(true);
  });
});
