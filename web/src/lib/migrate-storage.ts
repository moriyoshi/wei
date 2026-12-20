// The browser keys of the name before wei ("incus-provision.theme" and so on) are copied to the new ones once, so that
// the theme, the sidebar, the keymap and a login in this tab survive the rename. Imported first in main.tsx: the modules
// that read the keys are evaluated after it. An old key whose new one exists is only removed.
export const OLD_PREFIX = "incus-provision.";
export const NEW_PREFIX = "wei.";

export function migrateStorage(...stores: Storage[]): number {
  let moved = 0;
  for (const s of stores) {
    try {
      const old: string[] = [];
      for (let i = 0; i < s.length; i++) {
        const k = s.key(i);
        if (k?.startsWith(OLD_PREFIX)) old.push(k);
      }
      for (const k of old) {
        const nk = NEW_PREFIX + k.slice(OLD_PREFIX.length);
        const v = s.getItem(k);
        if (v !== null && s.getItem(nk) === null) {
          s.setItem(nk, v);
          moved++;
        }
        s.removeItem(k);
      }
    } catch {
      // storage refused (a privacy setting): nothing to move
    }
  }
  return moved;
}

try {
  migrateStorage(localStorage, sessionStorage);
} catch {
  // no storage at all
}
