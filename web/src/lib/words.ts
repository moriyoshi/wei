import { num } from "./format";

/** `one` for exactly 1, otherwise `many` (`one` and an "s" when not given): "line", "lines". */
export const plural = (n: number, one: string, many = `${one}s`): string => (n === 1 ? one : many);

/** A count with its word: "1 line", "1,204 lines". The figure has thousands separators, as everywhere in the product. */
export const count = (n: number, one: string, many?: string): string => `${num(n)} ${plural(n, one, many)}`;
