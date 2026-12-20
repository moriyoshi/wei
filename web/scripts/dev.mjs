// `npm run dev`: Vite with /provision proxied to PROVISION_TARGET.
// Without PROVISION_TARGET, the mock server is started too and stopped on exit.
import { spawn } from "node:child_process";

const children = [];
const env = { ...process.env };

if (!env.PROVISION_TARGET) {
  const port = env.MOCK_PORT ?? "8461";
  env.PROVISION_TARGET = `http://127.0.0.1:${port}`;
  children.push(spawn(process.execPath, ["mock/server.mjs", "--port", port], { stdio: "inherit", env }));
  console.log(`No PROVISION_TARGET set: using the mock on ${env.PROVISION_TARGET}`);
  console.log("Open http://localhost:5173/#login=dev");
}

children.push(
  spawn(process.execPath, ["node_modules/vite/bin/vite.js", ...process.argv.slice(2)], { stdio: "inherit", env }),
);

const stop = () => {
  for (const c of children) c.kill("SIGTERM");
};
process.on("SIGINT", () => {
  stop();
  process.exit(0);
});
process.on("SIGTERM", () => {
  stop();
  process.exit(0);
});
children.at(-1).on("exit", (code) => {
  stop();
  process.exit(code ?? 0);
});
