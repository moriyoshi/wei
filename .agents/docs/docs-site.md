# The documentation site

`docs/` is built into a website with [VitePress](https://vitepress.dev). The Markdown files stay exactly as the package
ships them: the site reads them in place, so there is one source and no copy to keep in step.

```sh
make docs-site     # npm ci and vitepress build, into docs/.vitepress/dist
make docs-dev      # a live server while you write
```

| Path | What it is |
|---|---|
| `docs/package.json`, `package-lock.json` | The only dependency is `vitepress`. |
| `docs/.vitepress/config.mts` | The site: title, search, the navigation and the sidebar. |
| `docs/.vitepress/theme/` | The default theme without Inter, and Krub for the text (`krub.css`, the web UI's WOFF2 subsets in `fonts/` with their OFL licence). Code stays monospace. |
| `docs/index.md`, `docs/public/logo-light.svg`, `logo-dark.svg` | The landing page and its logo (see below). Neither is shipped. |
| `docs/node_modules/`, `docs/.vitepress/cache`, `docs/.vitepress/dist` | Not in Git. |

Things to know:

- **A new page needs a line in the sidebar** of `docs/.vitepress/config.mts` (and one in `docs/README.md`). A page not listed
  there is still built and reachable, but not in the navigation.
- **The package ships `docs/*.md` and `docs/images/**/*.png`** (`packaging/deb/build.sh`), so nothing of the site is installed.
  Pages are top-level files; any other subfolder of `docs/` would not be shipped.
- **Headings use GitHub's rule for their fragment**, set in `slug()` in the config. VitePress's own turns `_` into `-` and
  `'` into `-s-`, which would break links such as `mcp-scripts.md#scripts-terminal_script`. `scripts/check-doc-links.py` checks
  the anchors by the same rule, so `make docs-check` covers the site too. The site build adds the check that every linked
  page exists.
- **The front page is `docs/index.md`**, a landing page (VitePress `layout: home`: the logo, the main links, six features). It is
  front matter only and not shipped (`packaging/deb/build.sh` leaves it out). `README.md`, the package's index, is the site's
  `/overview` (`rewrites`). The logo, also in the top bar, is `docs/public/logo-light.svg` and `logo-dark.svg`, in the web UI's colours (light: a circle in
  the main content's #f4f3ef; dark: white circle, letter face in #55c7bb), made by `scripts/logo/render.sh`; `docs/public/` is the site's and not shipped either.
- **Keep Vue syntax out of the pages**: `{{ ... }}` and bare `<tags>` outside code spans are read by VitePress as Vue. None of
  the pages has them now.
- `scripts/check-doc-links.py` skips `node_modules` and dot-folders in `docs/`.

## The pictures (`docs/images/web-ui/`)

The screenshots of the web UI are made, not taken by hand: `make docs-screenshots` runs `web/e2e-docs/docs-screenshots.spec.ts`
(config `web/playwright.docs.config.ts`) in the Playwright container (`web/scripts/pw.sh`) against the mock daemon, scenario
`docs` (`docsState()` in `web/mock/data.mjs`: fictional, tidy data), at 1280x800, scale 1, light theme, UTC, no motion. The
screens show a guest drawn from `web/e2e-docs/pictures/*.html` (rendered by the test and handed to the scripted SPICE server with
`-picture`); the Windows box pictures use the mock's `win_docs`, `win_piece_ms`, `win_hold_pieces` and `win_hold_stage` knobs
(`web/mock/windows.mjs`). `scripts/pngshrink` then writes each picture with at most 256 colours into `docs/images/web-ui/`
(about 1.8 MB for 30 pictures; keep each under about 150 KB, as the package carries them).

- Needs podman and a web build newer than `web/src` (`npm run build:og` in `web/`); a stale one stops the run on purpose.
- After a change to the UI that shows in a picture, run it and commit the new PNGs. Look at each one: nothing cut off, no
  spinner, no error banner.
- To add a picture: a `shot(page, "name")` in the spec, then an embed in the page with alt text and a short caption
  (`![what it shows](images/web-ui/name.png)`). `make docs-check` fails on a missing file.

## The Windows pictures (`docs/images/windows/`)

These four are real captures, not made by `make docs-screenshots` (which does not touch this folder): the web UI of a test
distribution, with a machine from a Windows Server 2025 Standard Evaluation (Desktop Experience) box built by our own box
builder, shrunk to a small size. They are retaken by hand when the page or Windows changes: take them at about 1280x800,
sign in on the console with a temporary password (the `vagrant` account has none), and replace the password with an unknown one
afterwards.

## Publishing (https://wei-wei.app/)

`.github/workflows/docs.yml` builds the site and publishes it on GitHub Pages on every push to `main` that touches `docs/`
(or by hand: Actions, "docs", "Run workflow"). It runs the link check, `npm ci` and `vitepress build`, and deploys
`docs/.vitepress/dist`. `docs/public/CNAME` names the domain, and the config writes `sitemap.xml` for it. Not run yet: it was
written before the repository was on GitHub.

Set once, by hand (not in the repository):

- **GitHub**: Settings, Pages, Source: "GitHub Actions"; Custom domain `wei-wei.app`; "Enforce HTTPS" once the certificate is
  issued. Verifying the domain for the account (Settings, Pages, "Add a domain") stops anyone else's repository from claiming it.
- **DNS** at the registrar, for the apex `wei-wei.app`: `A` records 185.199.108.153, 185.199.109.153, 185.199.110.153 and
  185.199.111.153, and `AAAA` records 2606:50c0:8000::153, 2606:50c0:8001::153, 2606:50c0:8002::153 and 2606:50c0:8003::153
  (GitHub's documented Pages addresses; check them against GitHub's docs when setting up). Optionally `www` as a `CNAME` to
  `moriyoshi.github.io`.
- `.app` domains are HTTPS-only in browsers (the whole TLD is on the HSTS preload list), so the site is unreachable until
  GitHub has issued the certificate, which it does after the DNS records resolve; that can take up to a day.

