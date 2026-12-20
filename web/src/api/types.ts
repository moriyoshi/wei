import type { components } from "./schema";

type S = components["schemas"];

export type TailnetOverview = S["TailnetOverview"];
export type TailnetMachine = S["TailnetMachine"];
export type TailnetEnvKey = S["TailnetEnvKey"];
export type TailnetRequest = S["TailnetRequest"];
export type TailnetEnvDefault = S["TailnetEnvDefault"];
export type TailnetSettings = S["TailnetSettings"];
export type TailnetMembersRequest = S["TailnetMembersRequest"];
export type TailnetMembersResult = S["TailnetMembersResult"];
export type TailnetState = S["TailnetState"];
export type Environment = S["Environment"];
export type Machine = S["Machine"];
export type MachineState = S["MachineState"];
export type Operation = S["Operation"];
export type OperationEvent = S["OperationEvent"];
export type StateEvent = S["StateEvent"];
export type Server = S["Server"];
export type Box = S["Box"];
export type BoxAdd = Omit<S["BoxAdd"], "type" | "force"> & { type?: "container" | "vm"; force?: boolean };
export type Snapshot = S["Snapshot"];
export type EnvironmentSnapshot = S["EnvironmentSnapshot"];
/** Defaults the daemon fills in are optional here. */
export type BoxLaunch = Omit<S["BoxLaunch"], "forwarded_ports"> & {
  forwarded_ports?: { type: "forwarded_port"; guest: number; host: number; protocol?: "tcp" | "udp" }[];
};
export type ForwardedPort = S["ForwardedPort"];
export type SSHConfig = S["SSHConfig"];
export type ConsoleSignInState = S["ConsoleSignIn"];
export type SignInPassword = S["SignInPassword"];
export type EnvironmentSpec = S["EnvironmentSpec"];
export type MachineSpec = S["MachineSpec"];
export type ProvisionMode = S["ProvisionMode"];
export type ProvisionerStatus = NonNullable<Machine["provisioners"]>[number];
export type MachinePort = NonNullable<Machine["ports"]>[number];
export type OperationAction = Operation["action"];
export type OperationStatus = Operation["status"];
export type ScreenKind = S["ScreenKind"];
export type ScreenInfo = S["ScreenInfo"];
export type WebTerminal = S["WebTerminal"];
export type WebTerminalList = S["WebTerminalList"];
export type ScreenRequest = S["ScreenRequest"];
export type KeyboardLayout = S["KeyboardLayout"];
export type KeyboardLayoutList = S["KeyboardLayoutList"];
export type ScreenSessionInfo = S["ScreenSession"];
export type ScreenRelayStats = S["ScreenRelayStats"];
export type DesktopApp = S["DesktopApp"];
export type DesktopLaunch = S["DesktopLaunch"];
export type DesktopWindow = S["DesktopWindow"];
export type DesktopWindows = S["DesktopWindows"];
export type DesktopOpened = S["DesktopOpened"];
export type DesktopSwitched = S["DesktopSwitched"];
export type DesktopClosed = S["DesktopClosed"];
export type TerminalSession = S["TerminalSessionInfo"];
export type McpToken = S["MCPToken"];
export type McpScreen = S["MCPScreenInfo"];

export type MachineMetrics = S["MachineMetrics"];
export type MetricsLatest = S["MetricsLatest"];
export type MetricsTrend = S["MetricsTrend"];
export type MachineTrend = S["MachineTrend"];
export type MachineLatest = S["MachineLatest"];
export type MetricsSampling = S["MetricsSampling"];
export type MetricOperation = S["MetricOperation"];

export type LogRecord = S["LogRecord"];
export type LogStatus = S["LogStatus"];
export type LogState = S["LogState"];
export type LogPage = S["LogPage"];
export type LogDropped = S["LogDropped"];
export type LogSeverity = S["LogSeverity"];
export type EnvironmentLogStatus = S["EnvironmentLogStatus"];
export type LogsDeleted = S["LogsDeleted"];
export type TelemetryStatus = S["TelemetryStatus"];
export type TelemetryState = S["TelemetryState"];
export type TelemetryDropped = S["TelemetryDropped"];
export type TraceSummary = S["TraceSummary"];
export type TracePage = S["TracePage"];
export type Span = S["Span"];
export type SpanEvent = S["SpanEvent"];
export type Trace = S["Trace"];
export type AppMetricInfo = S["AppMetricInfo"];
export type AppMetricList = S["AppMetricList"];
export type AppMetricPoint = S["AppMetricPoint"];
export type AppMetricSeries = S["AppMetricSeries"];
export type AppMetricRange = S["AppMetricRange"];
export type UploadSession = S["UploadSession"];
export type WindowsISO = S["WindowsISO"];
export type WindowsEdition = S["WindowsEdition"];
export type WindowsLicence = S["WindowsLicence"];
export type WindowsBoxCreate = Omit<
  S["WindowsBoxCreate"],
  "disk_gib" | "product_key" | "keep_iso" | "fetch_drivers"
> & { disk_gib?: number; product_key?: string; keep_iso?: boolean; fetch_drivers?: boolean };
