/** The contract's `Name`: letters, digits, dots, dashes and underscores, up to 63 characters. */
export const NAME_PATTERN = "[A-Za-z0-9][A-Za-z0-9_.\\-]{0,62}";
export const NAME_HINT = "Letters, digits, dots, dashes and underscores. Up to 63 characters.";

/** "a", "a and b", "a, b and c" */
export function joinNames(names: string[]): string {
  if (names.length < 2) return names.join("");
  return `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;
}

/** The daemon keeps this prefix for its own temporary snapshots. */
export const RESERVED_PREFIX = "provision-tmp-";
export const RESERVED_REASON = `Names starting with ${RESERVED_PREFIX} are reserved. Pick another name.`;

/** A reason the name can't be used, if there is one the contract names. */
export function nameProblem(name: string): string | undefined {
  return name.startsWith(RESERVED_PREFIX) ? RESERVED_REASON : undefined;
}
