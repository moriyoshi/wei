/**
 * Hands `data` to the browser as a file called `name`: a link is made, clicked and removed, and the object URL is let go
 * a while after, so the browser has started the save by then.
 */
export function saveBlob(name: string, data: Blob | string, type = "application/octet-stream"): void {
  const blob = typeof data === "string" ? new Blob([data], { type }) : data;
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

/**
 * Follows a link that the server answers with `Content-Disposition: attachment`, so that the browser saves what arrives to disk as it
 * arrives. A link made, clicked and removed; `download` keeps a refusal (which is an error page, not a file) from taking the page away.
 */
export function followDownload(url: string, name: string): void {
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.rel = "noopener noreferrer";
  a.style.display = "none";
  document.body.appendChild(a);
  a.click();
  a.remove();
}
