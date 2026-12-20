import { defineConfig } from "vitepress";

// The fragment of a heading as GitHub makes it, which is also the rule of scripts/check-doc-links.py:
// lower case, spaces become hyphens, anything but letters, digits, hyphens and underscores goes. The
// links between the pages are written for that rule, so the site must use it (VitePress's own turns
// "_" into "-" and "'" into "-s-").
const slug = (s: string) =>
  s
    .trim()
    .toLowerCase()
    .replace(/ /g, "-")
    .replace(/[^\p{L}\p{N}_-]/gu, "");

// The pages are the Markdown files of this folder, as they are: the package ships them
// unchanged, and they link to each other by file name. Nothing else here is shipped.
export default defineConfig({
  title: "wei",
  description: "Keep loops tight: development machines for your edit, run and test loop",
  lang: "en",
  cleanUrls: true,
  // Published at https://wei-wei.app/ (.github/workflows/docs.yml, docs/public/CNAME).
  sitemap: { hostname: "https://wei-wei.app/" },
  lastUpdated: false,
  // Not pages: the node packages, and the generated site.
  srcExclude: ["node_modules/**", ".vitepress/**"],
  // The package's index is README.md; on the site it is /overview, and the front page is index.md (a landing page with
  // the logo, not shipped in the package: packaging/deb/build.sh leaves it out).
  rewrites: { "README.md": "overview.md" },
  markdown: { anchor: { slugify: slug } },
  // Dead links fail the build. (The same check, for the repository, is `make docs-check`.)
  ignoreDeadLinks: false,
  themeConfig: {
    logo: { light: "/logo-light.svg", dark: "/logo-dark.svg", alt: "" },
    search: { provider: "local" },
    socialLinks: [{ icon: "github", link: "https://github.com/moriyoshi/wei" }],
    nav: [
      { text: "Get started", link: "/getting-started" },
      { text: "Install", link: "/install" },
      { text: "AI clients", link: "/mcp" },
    ],
    sidebar: [
      {
        text: "Start",
        items: [
          { text: "Overview", link: "/overview" },
          { text: "Concepts", link: "/concepts" },
          { text: "Getting started", link: "/getting-started" },
          { text: "Features", link: "/features" },
        ],
      },
      {
        text: "Install and run",
        items: [
          { text: "Install on Debian", link: "/install" },
          { text: "Install on Windows (WSL)", link: "/install-wsl" },
          { text: "Settings", link: "/configuration" },
          { text: "The API", link: "/api-compat" },
        ],
      },
      {
        text: "Using it",
        items: [
          { text: "The command line", link: "/cli" },
          { text: "Vagrant compatibility", link: "/vagrant-compat" },
          { text: "The guest agent and its updates", link: "/guest-agent" },
          { text: "HTTPS in a machine (certificates)", link: "/certificates" },
          { text: "The catalog of boxes", link: "/catalog" },
          { text: "Windows machines", link: "/windows" },
          { text: "Windows box from an ISO", link: "/windows-box-from-iso" },
          { text: "USB devices", link: "/usb" },
          { text: "Plugins", link: "/plugins" },
          { text: "Making a plugin package", link: "/plugin-authors" },
        ],
      },
      {
        text: "The web UI",
        items: [
          { text: "A tour of the web UI", link: "/web-ui" },
          { text: "Other addresses and proxies", link: "/configuration#reaching-the-ui-by-another-address" },
          { text: "The web terminal", link: "/web-terminal" },
          { text: "Screens", link: "/screens" },
        ],
      },
      {
        text: "Observability",
        items: [
          { text: "Overview", link: "/observability" },
          { text: "What a machine uses", link: "/usage" },
          { text: "The logs of a machine", link: "/logs" },
          { text: "Traces and metrics of applications", link: "/telemetry" },
        ],
      },
      {
        text: "Tailscale",
        items: [
          { text: "Reaching your machines", link: "/tailscale" },
          { text: "Setting it up", link: "/tailscale-setup" },
          { text: "Machines on the network", link: "/tailscale-machines" },
          { text: "SSH and SFTP", link: "/tailscale-ssh" },
          { text: "From the web UI", link: "/tailscale-web" },
          { text: "The tailnet command", link: "/tailscale-cli" },
          { text: "The API", link: "/tailscale-api" },
          { text: "Troubleshooting, limits, security", link: "/tailscale-troubleshooting" },
        ],
      },
      {
        text: "AI clients (MCP)",
        items: [
          { text: "Connecting and terminals", link: "/mcp" },
          { text: "Screens", link: "/mcp-screens" },
          { text: "Scripts", link: "/mcp-scripts" },
        ],
      },
    ],
    outline: { level: [2, 3] },
    footer: { message: "Apache License 2.0" },
  },
});
