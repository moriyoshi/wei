// Provisioner output for the mock: ANSI colour, long logs, split UTF-8, hostile bytes.

const enc = new TextEncoder();
const E = "\x1b";

export function* aptOutput(name) {
  yield `${E}[1m==> ${name}: Running provisioner${E}[0m\n`;
  yield `${E}[32mHit:1${E}[0m http://deb.debian.org/debian trixie InRelease\n`;
  yield `${E}[33mGet:2${E}[0m http://deb.debian.org/debian trixie-updates InRelease [47.3 kB]\n`;
  for (const p of ["nginx", "libssl3", "ca-certificates", "curl"]) {
    yield `Selecting previously unselected package ${p}.\n`;
    yield `Unpacking ${p} (1.26.3-1) ...\n`;
    yield `${E}[2mSetting up ${p} ...${E}[0m\n`;
  }
  yield `\r  12%\r  47%\r 100%\n`;
  yield `${E}[38;5;208mwarning:${E}[0m locale not set, using C\n`;
  yield `${E}[1;32mDone.${E}[0m\n`;
}

export function* longOutput(n = 30000) {
  for (let i = 1; i <= n; i++) {
    const c = 31 + (i % 6);
    yield `${E}[${c}mline ${i}${E}[0m  ${"x".repeat(i % 40)} package-${i % 977} configured\n`;
  }
}

/** Yields byte chunks; characters are cut in the middle on purpose. */
export function* utf8Output() {
  const bytes = enc.encode("héllo wörld ✓ 日本語 🎉 done\n");
  for (let i = 0; i < bytes.length; i += 1) yield bytes.subarray(i, i + 1);
}

export function* hostileOutput() {
  yield `<img src=x onerror="window.__pwned=1">\n`;
  yield `<script>window.__pwned=1</script>\n`;
  yield `clipboard: ${E}]52;c;cHduZWQ=\x07(OSC 52 write attempted)\n`;
  yield `link: ${E}]8;;https://evil.example/\x07Click for your invoice${E}]8;;\x07\n`;
  yield `title: ${E}]0;pwned\x07${E}[2J${E}[Hscreen clear attempted${E}[5A${E}[2K\n`;
  yield `bell\x07 backspace\b\b\b nul\0 c1:\u009b2J ${E}[31mred${E}[0m bidi:‮evil\n`;
  yield `${E}[?1049hAlt screen attempted${E}[?1049l\n`;
}

export function* failOutput() {
  yield `${E}[1m==> worker: Running provisioner: app${E}[0m\n`;
  yield `./bin/migrate: running 12 migrations\n`;
  yield { stderr: `${E}[31mError:${E}[0m relation "users" does not exist\n` };
  yield { stderr: `migration 0007 failed\n` };
}

export function toBytes(chunk) {
  return typeof chunk === "string" ? enc.encode(chunk) : chunk;
}
