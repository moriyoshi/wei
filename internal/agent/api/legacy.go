package api

// What the guest agent was called before the product was called wei
// (incus-provision-agent). Guests that were made then run an agent that lives
// at these paths, speaks the old link token, and is moved to the new names by
// the next agent update (cmd/wei-agent: install). Until then the supervisor
// talks to it through LegacyLayoutFor.

const (
	LegacyInstallDir  = "/usr/local/lib/incus-provision"
	LegacyInstallPath = LegacyInstallDir + "/incus-provision-agent"
	LegacyStateDir    = "/var/lib/incus-provision-agent"
	LegacyRunDir      = "/run/incus-provision-agent"
	LegacySocketPath  = LegacyRunDir + "/agent.sock"
	LegacyServiceName = "incus-provision-agent"
	// LegacyDesktopRunBase is where the old agent's desktops keep their sockets.
	LegacyDesktopRunBase = "/run/incus-provision-desktop"
	// LegacyLinkUpgrade is the Upgrade header the old agent expects on the link stream.
	LegacyLinkUpgrade = "incus-provision-link/1"
	// LegacyLinkInterface is the interface the old agent made for the link.
	LegacyLinkInterface = "incusprov0"

	LegacyWindowsInstallDir  = `C:\Program Files\incus-provision-agent`
	LegacyWindowsInstallPath = LegacyWindowsInstallDir + `\incus-provision-agent.exe`
	LegacyWindowsStateDir    = `C:\ProgramData\incus-provision-agent`
)

// LegacyLayoutFor is LayoutFor for an agent that still has the old names.
func LegacyLayoutFor(os GuestOS) Layout {
	if os == OSWindows {
		return Layout{OS: OSWindows, InstallDir: LegacyWindowsInstallDir, InstallPath: LegacyWindowsInstallPath, StateDir: LegacyWindowsStateDir, Sep: `\`, Legacy: true}
	}
	return Layout{OS: OSLinux, InstallDir: LegacyInstallDir, InstallPath: LegacyInstallPath, StateDir: LegacyStateDir, Sep: "/", Legacy: true}
}

// LinkUpgradeFor is the Upgrade header value of the link stream the agent of this layout expects.
func (l Layout) LinkUpgradeFor() string {
	if l.Legacy {
		return LegacyLinkUpgrade
	}
	return LinkUpgrade
}
