import type { KeyboardLayout } from "../api/types";
import { cleanText } from "./screen";

const PICK_KEY = "wei.keymap";

/** What this person last picked in the toolbar, in this browser. Only an explicit pick is kept, never a guess. */
export function lastPick(): string | undefined {
  try {
    const v = localStorage.getItem(PICK_KEY);
    return v && /^[A-Za-z0-9_().+-]{1,64}$/.test(v) ? v : undefined;
  } catch {
    return undefined; // storage that is blocked or full is no reason to fail
  }
}

export function rememberPick(id: string) {
  try {
    localStorage.setItem(PICK_KEY, id);
  } catch {
    // not kept
  }
}

const baseOf = (id: string) => id.split("(")[0]!;
export const isVariant = (l: KeyboardLayout) => l.id.includes("(");

/** Where the language alone does not lead to the layout people mean (the ones with several countries). */
const PREFERRED: Record<string, string> = { en: "us", sr: "rs", ne: "np" };

/** The layouts a language tag points to, the likeliest first: "ja" is jp, "de-CH" is ch, "pt-BR" is br, "en-GB" is gb. */
function candidates(tag: string, layouts: readonly KeyboardLayout[]): KeyboardLayout[] {
  const [lang = "", ...rest] = tag.toLowerCase().split("-");
  if (!/^[a-z]{2,3}$/.test(lang)) return [];
  const region = rest.find((r) => /^[a-z]{2}$/.test(r))?.toUpperCase();
  const plain = layouts.filter((l) => !l.extra && !isVariant(l));
  const out = plain.filter((l) => l.languages.includes(lang));
  if (region)
    for (const l of plain)
      if (l.id === region.toLowerCase() && l.countries.includes(region) && !out.includes(l)) out.push(l);
  const rank = (l: KeyboardLayout): (number | string)[] => [
    region && l.countries.includes(region) ? 0 : 1,
    region && l.id === region.toLowerCase() ? 0 : 1,
    PREFERRED[lang] === l.id ? 0 : 1,
    l.id === lang ? 0 : 1,
    l.countries.length === 0 ? 0 : 1, // the layout of the language itself, not of one country
    l.languages.length,
    l.id,
  ];
  return out.sort((a, b) => {
    const x = rank(a);
    const y = rank(b);
    for (let i = 0; i < x.length; i++) if (x[i] !== y[i]) return x[i]! < y[i]! ? -1 : 1;
    return 0;
  });
}

/** The layout to start a desktop with, from the browser's languages (`navigator.languages`): the first that leads anywhere, else us. */
export function layoutFor(languages: readonly string[], layouts: readonly KeyboardLayout[]): string {
  for (const tag of languages) {
    const c = candidates(tag, layouts)[0];
    if (c) return c.id;
  }
  return "us";
}

/** The layouts of the browser's languages, for the picker to show early (each language's likeliest and its neighbours, a few). */
export function likelyLayouts(
  languages: readonly string[],
  layouts: readonly KeyboardLayout[],
  max = 6,
): KeyboardLayout[] {
  const out: KeyboardLayout[] = [];
  for (const tag of languages) {
    for (const c of candidates(tag, layouts).slice(0, 3)) if (!out.includes(c)) out.push(c);
    if (out.length >= max) break;
  }
  return out.slice(0, max);
}

/** What to call a layout: its description from the list, else its id. */
export function layoutName(layouts: readonly KeyboardLayout[] | undefined, id: string | undefined): string {
  if (!id) return "";
  return layouts?.find((l) => l.id === id)?.description ?? cleanText(id, 40);
}

export interface LayoutRow {
  layout: KeyboardLayout;
  /** A variant shows under its layout. */
  depth: 0 | 1;
  current: boolean;
  likely: boolean;
}

const fold = (s: string) => s.normalize("NFKD").replace(/\p{M}/gu, "").toLowerCase();

/** How well a search fits a layout: lower is better, undefined for no match. Every word has to be in the name, id, language or country. */
function match(l: KeyboardLayout, words: readonly string[]): number | undefined {
  const name = fold(l.description);
  const id = l.id.toLowerCase();
  const hay = [name, id, ...l.languages.map((x) => x.toLowerCase()), ...l.countries.map((x) => x.toLowerCase())];
  let score = 0;
  for (const w of words) {
    if (id === w) score += 0;
    else if (hay.slice(2).includes(w)) score += 1;
    else if (id.startsWith(w) || name.startsWith(w)) score += 2;
    else if (name.split(/[\s(),/-]+/).some((p) => p.startsWith(w))) score += 3;
    else if (name.includes(w) || id.includes(w)) score += 5;
    else return undefined;
  }
  return score;
}

/**
 * The rows of the picker. Without a search: the current layout, then those of the browser's languages, then the rest by name with
 * variants under their layout; non-standard ("extra") layouts only when searched. With a search: the fitting ones, best first, the
 * current one ahead of equals.
 */
export function layoutRows(
  layouts: readonly KeyboardLayout[],
  o: { search: string; current?: string; languages: readonly string[] },
): LayoutRow[] {
  const words = fold(o.search).split(/\s+/).filter(Boolean);
  const likely = new Set(likelyLayouts(o.languages, layouts).map((l) => l.id));
  const row = (l: KeyboardLayout, depth: 0 | 1 = 0): LayoutRow => ({
    layout: l,
    depth,
    current: l.id === o.current,
    likely: likely.has(l.id),
  });
  if (words.length) {
    const hits = layouts
      .map((l) => ({ l, s: match(l, words) }))
      .filter((x): x is { l: KeyboardLayout; s: number } => x.s !== undefined)
      .sort(
        (a, b) =>
          a.s - b.s ||
          Number(b.l.id === o.current) - Number(a.l.id === o.current) ||
          Number(a.l.extra) - Number(b.l.extra) ||
          a.l.description.length - b.l.description.length ||
          (a.l.id < b.l.id ? -1 : 1),
      );
    return hits.map((x) => row(x.l, isVariant(x.l) ? 1 : 0));
  }
  const rows: LayoutRow[] = [];
  const seen = new Set<string>();
  const add = (l: KeyboardLayout | undefined, depth: 0 | 1 = 0) => {
    if (!l || seen.has(l.id)) return;
    seen.add(l.id);
    rows.push(row(l, depth));
  };
  add(layouts.find((l) => l.id === o.current));
  for (const l of likelyLayouts(o.languages, layouts)) add(l);
  const plain = layouts.filter((l) => !l.extra);
  const bases = plain.filter((l) => !isVariant(l)).sort((a, b) => a.description.localeCompare(b.description));
  for (const b of bases) {
    add(b);
    for (const v of plain.filter((l) => isVariant(l) && baseOf(l.id) === b.id)) add(v, 1);
  }
  for (const l of plain) add(l, 1); // a variant whose layout is not in the list
  return rows;
}
