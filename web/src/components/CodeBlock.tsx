import { type JSX } from "solid-js";
import { CopyButton } from "./CopyButton";

/** A command or a file, with a button that copies exactly what is shown. */
export function CodeBlock(p: { title: string; text: string; children?: JSX.Element }) {
  return (
    <div class="stack" role="group" aria-label={p.title}>
      <div class="row row-between">
        <span class="label">{p.title}</span>
        <CopyButton small label="Copy" text={() => p.text} />
      </div>
      <pre class="cmd mono">{p.text}</pre>
      {p.children}
    </div>
  );
}
