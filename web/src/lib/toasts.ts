import { createStore, produce } from "solid-js/store";

export interface Toast {
  id: number;
  kind: "info" | "success" | "error";
  text: string;
  href?: string;
  linkLabel?: string;
}

const [toasts, setToasts] = createStore<Toast[]>([]);
let next = 1;
export { toasts };

export function dismissToast(id: number) {
  setToasts(produce((t) => void t.splice(0, t.length, ...t.filter((x) => x.id !== id))));
}

export function toast(t: Omit<Toast, "id">, ms = t.kind === "error" ? 15_000 : 6_000) {
  const id = next++;
  setToasts(produce((list) => void list.push({ ...t, id })));
  setTimeout(() => dismissToast(id), ms);
  return id;
}
