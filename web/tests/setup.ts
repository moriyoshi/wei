import { afterEach } from "vitest";
import { cleanup } from "@solidjs/testing-library";

afterEach(() => {
  cleanup();
  document.body.innerHTML = "";
  sessionStorage.clear();
});

window.scrollTo = () => {};
