---
# The site's landing page (VitePress "home" layout). Not shipped in the package: its index is README.md, which the site
# shows as /overview. The logo is docs/public/logo-light.svg and logo-dark.svg (scripts/logo/render.sh), in the web UI's colours.
layout: home

hero:
  name: wei
  text: Keep loops tight.
  tagline: Describe your machines once. Bring them up, break them, bring them back. Containers and virtual machines for your edit, run and test loop, from the command line or the browser.
  image:
    light: /logo-light.svg
    dark: /logo-dark.svg
    alt: The wei logo, the character 维 in a white circle
  actions:
    - theme: brand
      text: Get started
      link: /getting-started
    - theme: alt
      text: Install on Debian
      link: /install
    - theme: alt
      text: Install on Windows (WSL)
      link: /install-wsl
    - theme: alt
      text: Overview
      link: /overview

features:
  - title: Describe once, bring up anywhere
    details: A Vagrantfile says what the machines are. wei takes Vagrant's commands and options, and brings the same machines up on any computer that runs it.
    link: /vagrant-compat
    linkText: Vagrant compatibility
  - title: Break it, bring it back
    details: Snapshot before a risky change and restore after, for one machine or a whole environment. Or destroy it and start fresh.
    link: /getting-started
    linkText: Get started
  - title: Your code, inside the machine
    details: Folders shared with the machine and ports forwarded to it, so you edit where you like and run where it belongs.
    link: /cli
    linkText: The command line
  - title: A terminal and a screen in the browser
    details: A terminal that survives a reload, the desktop or console of a Linux or Windows machine, and what each machine uses and logs.
    link: /web-ui
    linkText: Tour the web UI
  - title: Reach it from anywhere
    details: Machines can join your Tailscale network as devices of their own, with SSH and the web UI reachable there.
    link: /tailscale
    linkText: Tailscale
  - title: AI clients too
    details: An AI client can use a machine's terminal and screen through MCP, within limits you set, and you can watch or take over.
    link: /mcp
    linkText: Connect an AI client
---
