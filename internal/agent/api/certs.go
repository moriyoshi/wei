package api

// The machine's own certificates (`wei-agent cert`, docs/egress.md "Certificates for the machines"). The agent holds no secret of the
// plugin's: it makes a key in the machine, sends the plugin a certificate request over the relay of the `certs` plugin and writes what
// comes back. The plugin decides the names from the machine's grant, never from the request.
const (
	// CertsPlugin is the plugin that issues them (and the name of its relay).
	CertsPlugin = "certs"
	// CertsRunDir is where `cert get` writes a certificate's files by default (a folder of this name under it); it is tmpfs, so a reboot
	// loses the files and the agent makes them again.
	CertsRunDir = RunDir + "/certs"
	// CertsStateName is the folder of the agent's records of what it keeps up to date, under its state folder.
	CertsStateName = "certs"
	// CertsRenewAfterNum/Den: a certificate is renewed when this part of its lifetime has gone.
	CertsRenewAfterNum = 2
	CertsRenewAfterDen = 3
)

// The paths the agent asks of the plugin (the daemon lets a machine reach exactly these two).
const (
	CertsPathIssue = "/v1/internal/issue"
	CertsPathMine  = "/v1/internal/mine"
)
