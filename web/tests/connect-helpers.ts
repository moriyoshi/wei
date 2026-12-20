export const ch = (...n: number[]) => String.fromCharCode(...n);

/** Reads a command line the way sh does: the words it would start the program with. */
export function shWords(s: string): string[] {
  const out: string[] = [];
  let cur = "",
    inWord = false,
    i = 0;
  while (i < s.length) {
    const c = s[i]!;
    if (c === "'") {
      const j = s.indexOf("'", i + 1);
      if (j < 0) throw new Error("unterminated quote");
      cur += s.slice(i + 1, j);
      inWord = true;
      i = j + 1;
    } else if (c === "\\" && s[i + 1] === "'") {
      cur += "'";
      inWord = true;
      i += 2; // the only backslash the quoting writes: a quote between two quoted parts
    } else if (c === " ") {
      if (inWord) out.push(cur);
      cur = "";
      inWord = false;
      i++;
    } else if (/[\\"$`;&|<>(){}*?~#!\n]/.test(c)) {
      throw new Error(`unquoted ${JSON.stringify(c)} in ${s}`);
    } else {
      cur += c;
      inWord = true;
      i++;
    }
  }
  if (inWord) out.push(cur);
  return out;
}
/** PowerShell: single quotes, a doubled quote is one quote; the curly single quotes count as quotes too. */
export function psWords(s: string): string[] {
  const Q = /['‘’‚‛]/;
  const out: string[] = [];
  let cur = "",
    inWord = false,
    i = 0;
  while (i < s.length) {
    const c = s[i]!;
    if (Q.test(c)) {
      i++;
      inWord = true;
      for (;;) {
        if (i >= s.length) throw new Error("unterminated quote");
        if (Q.test(s[i]!)) {
          if (i + 1 < s.length && Q.test(s[i + 1]!)) {
            cur += s[i];
            i += 2;
            continue;
          }
          i++;
          break;
        }
        cur += s[i++];
      }
    } else if (c === " ") {
      if (inWord) out.push(cur);
      cur = "";
      inWord = false;
      i++;
    } else if (/[`"$;&|<>(){}@#,\n]/.test(c)) throw new Error(`unquoted ${JSON.stringify(c)} in ${s}`);
    else {
      cur += c;
      inWord = true;
      i++;
    }
  }
  if (inWord) out.push(cur);
  return out;
}
