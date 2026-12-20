export const keys = {
  server: ["server"] as const,
  environments: ["environments"] as const,
  runningOps: ["operations", "running"] as const,
  recentOps: (env = "", machine = "") => ["operations", "recent", env, machine] as const,
  /** The change log (the state stream's `changes` event refreshes every list of it). */
  changes: (f: { environment?: string; kind?: string; by?: string; limit?: number }) =>
    ["changes", f.environment ?? "", f.kind ?? "", f.by ?? "", f.limit ?? 50] as const,
  operation: (id: string) => ["operation", id] as const,
  boxes: ["boxes"] as const,
  /** The catalog of ready-made boxes and which are built (a `boxes` event or the end of a box operation refreshes it). */
  boxCatalog: ["box-catalog"] as const,
  boxCatalogProblems: ["box-catalog-problems"] as const,
  /** The host's USB devices, and what one machine has of them (`present`). The daemon sends no event for the host's list. */
  hostUsb: ["host-usb"] as const,
  machineUsb: (env: string, machine: string) => ["machine-usb", env, machine] as const,
  snapshots: (env: string, machine: string) => ["snapshots", env, machine] as const,
  envSnapshots: (env: string) => ["env-snapshots", env] as const,
  spec: (env: string) => ["spec", env] as const,
  screens: (env: string, machine: string) => ["screens", env, machine] as const,
  webTerminals: (env: string, machine: string) => ["web-terminals", env, machine] as const,
  desktopApps: (env: string, machine: string, q = "") => ["desktop-apps", env, machine, q] as const,
  ssh: (env: string, machine: string) => ["ssh", env, machine] as const,
  terminalSessions: ["terminal-sessions"] as const,
  mcpTokens: ["mcp-tokens"] as const,
  mcpScreens: ["mcp-screens"] as const,
  keyboardLayouts: ["keyboard-layouts"] as const,
  usage: (env: string, machine: string, range: string) => ["usage", env, machine, range] as const,
  envTrend: (env: string) => ["env-trend", env] as const,
  tailnet: ["tailnet"] as const,
  egress: ["egress"] as const,
  /** Everything of one environment's egress (the state stream refreshes them all): its rules, machines, pending and log. */
  egressEnv: (env: string) => ["egress-env", env] as const,
  egressLog: (env: string) => ["egress-env", env, "log"] as const,
  /** The certificate manager of one environment (overview, issuance log): under the egress key, so the state stream's egress event refreshes them. */
  certs: (env: string) => ["egress-env", env, "certs"] as const,
  /** What Vagrantfiles ask of the certificate manager, over the environments where it is on (the tray's cards). */
  certsWaiting: (envs: string[]) => ["egress-env", "*", "certs-proposals", envs.join(",")] as const,
  /** Every list of them (under the egress key, so that the state stream's `egress` event refreshes it too). */
  certsWaitingAll: ["egress-env", "*", "certs-proposals"] as const,
  certsIssued: (env: string, kind: string) => ["egress-env", env, "certs", "issued", kind] as const,
  /** The machines' own certificates (all of the environment's, or one machine's with its name): refreshed with the certs overview. */
  certsInternal: (env: string, machine: string) => ["egress-env", env, "certs", "internal", machine] as const,
  /** The ssh-agent overview (what waits for a person, the daemon's settings): the state stream feeds it. */
  sshAgent: ["ssh-agent"] as const,
  sshAgentMachine: (env: string, machine: string) => ["ssh-agent-machine", env, machine] as const,
  sshAgentLog: (env: string) => ["ssh-agent-log", env] as const,
  /** The introspection overview (the table of what can be granted, the machines that have something): the state stream feeds it. */
  introspection: ["introspection"] as const,
  introspectionMachine: (env: string, machine: string) => ["introspection-machine", env, machine] as const,
  introspectionLog: (env: string, machine: string) => ["introspection-log", env, machine] as const,
  /** One environment's plugins (the state stream's `plugins` event refreshes them). */
  pluginsEnv: (env: string) => ["plugins-env", env] as const,
  /** The plugins that ship with the daemon and their manifests, as a launch reads them before the environment exists. */
  pluginsShipped: ["plugins-shipped"] as const,
  /** One skill of a plugin with the text of its files (from the package `digest`, "" for the plugin the daemon offers). */
  pluginSkill: (plugin: string, skill: string, digest: string) => ["plugin-skill", plugin, skill, digest] as const,
  /** The third-party packages the daemon holds (staged or on somewhere), and what the daemon's policy allows for them. */
  pluginPackages: ["plugin-packages"] as const,
  pluginPolicy: ["plugin-policy"] as const,
  /** The publishers' keys a person trusts (the trust list). */
  pluginTrust: ["plugin-trust"] as const,
  /** The Gossip section of one environment: the repository's status (the plugin's), its remotes, its pushes (the `changes` event refreshes them). */
  gossipStatus: (env: string) => ["gossip", env, "status"] as const,
  /** The pushes that wait, over the environments that have Gossip on (the tray). */
  gossipWaiting: (envs: string[]) => ["gossip", "", "pushes", envs.join(",")] as const,
  gossipRemotes: (env: string) => ["gossip", env, "remotes"] as const,
  gossipPushes: (env: string) => ["gossip", env, "pushes"] as const,
  gossipLog: (env: string, machine: string, ref: string) => ["gossip", env, "log", machine, ref] as const,
  gossipDiff: (env: string, machine: string, ref: string) => ["gossip", env, "diff", machine, ref] as const,
  /** The job queue of one environment (the jobs plugin's `GET /v1/jobs`). */
  jobs: (env: string) => ["jobs", env] as const,
  /** The enabled plugins of every environment and the plugins that Vagrantfiles propose (the state stream's `plugins` event feeds it). */
  pluginsOverview: ["plugins-overview"] as const,
  /** Every environment's volumes, the requests of machines for a volume that wait, and the settings (the state stream's `volumes` event). */
  volumesOverview: ["volumes-overview"] as const,
  /** One environment's volumes (the state stream's `volumes` event feeds it). */
  volumesEnv: (env: string) => ["volumes-env", env] as const,
  volumeFiles: (env: string, volume: string) => ["volume-files", env, volume] as const,
  volumeSnapshots: (env: string, volume: string) => ["volume-snapshots", env, volume] as const,
  machineVolumes: (env: string, machine: string) => ["machine-volumes", env, machine] as const,
  logStatus: (env: string, machine: string) => ["log-status", env, machine] as const,
  telemetryStatus: (env: string, machine: string) => ["telemetry-status", env, machine] as const,
  envLogStatus: (env: string) => ["log-status", env] as const,
};
