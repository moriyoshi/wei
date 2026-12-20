package api

// Services: a machine made from a box of the catalog that is a service (PostgreSQL, Valkey, NATS) says how it stands, where its
// credentials are and how to connect (docs/catalog.md, .agents/docs/design/catalogue-boxes.md). What is here never carries a password:
// the password is in the machine's credentials volume, a secret volume of the environment (docs/volumes.md).

// ServiceState is where a service stands.
type ServiceState string

const (
	// ServiceReady: the service answers its health check.
	ServiceReady ServiceState = "ready"
	// ServiceStarting: the machine's first-boot set-up is running, or the service does not answer yet.
	ServiceStarting ServiceState = "starting"
	// ServiceFailed: the first-boot set-up failed, or the service stopped answering after it was ready.
	ServiceFailed ServiceState = "failed"
	// ServiceUnknown: the daemon does not know: the machine is not running, or its agent is too old to say.
	ServiceUnknown ServiceState = "unknown"
)

// ServicePort is a port a service listens on in its machine.
type ServicePort struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}

// ServiceCredentials says where the service's credentials are: a secret volume of the environment, and the files in it. It names
// the keys, never a value.
type ServiceCredentials struct {
	// Volume is the secret volume's name.
	Volume string `json:"volume"`
	// Path is where the service's machine has the files (`<Path>/password`).
	Path string `json:"path"`
	// Keys are the files in the volume.
	Keys []string `json:"keys"`
}

// ServiceStatus is the service of a machine made from a box of the catalog that is one. It is present for such a machine whatever
// its state, and absent for any other.
type ServiceStatus struct {
	// Entry and Version are the catalog entry the machine's box is from ("postgres", "17").
	Entry   string `json:"entry"`
	Version string `json:"version"`
	// State is where the service stands; Detail says why when it is not ready.
	State  ServiceState `json:"state"`
	Detail string       `json:"detail,omitempty"`
	// Watching: the guest agent tells the daemon when the service becomes ready or stops. False while the machine does not run,
	// and for a machine whose agent is older than that.
	Watching bool          `json:"watching"`
	Ports    []ServicePort `json:"ports"`
	// Connection is how to connect, with no password in it: "postgres://app@HOST:5432/app".
	Connection string `json:"connection,omitempty"`
	// Credentials says where the password is.
	Credentials *ServiceCredentials `json:"credentials,omitempty"`
}

// The parameters a Vagrantfile gives a box (`i.parameter "database", "shop"`): MachineSpec.Parameters. A box declares them
// (Parameter); see .agents/docs/design/box-parameters.md.
const (
	// ParameterPassword is the one parameter that every service has: a fixed password, for development. Absent, the daemon makes
	// one. Its value is never returned (Redacted), logged or written to the change log.
	ParameterPassword = "password"
	// MaxDeclaredParameters is the most parameters a box declares.
	MaxDeclaredParameters = 16
	// MaxParameters is the most answers a machine's spec holds: every declared parameter and the service's `password`.
	MaxParameters = MaxDeclaredParameters + 1
	// MaxParameterValue is the longest value of a parameter: 4 KiB of a file, base64-encoded (`from_file:` with `encoding:
	// "base64"`) is 5464 characters.
	MaxParameterValue = 5464
	// DefaultParameterLength is the longest value a parameter takes when its declaration does not say.
	DefaultParameterLength = 256
	// MaxParameterFile is the largest file `from_file:` reads: the CLI refuses a bigger one, naming the file.
	MaxParameterFile = 4096
)

// CatalogService is what an entry says of the service it runs.
type CatalogService struct {
	Ports []ServicePort `json:"ports"`
	// CredentialsVolume is what the machine's credentials volume is called ("{{machine}}-credentials"), and CredentialsKeys the
	// files it holds.
	CredentialsVolume string   `json:"credentials_volume"`
	CredentialsKeys   []string `json:"credentials_keys"`
	// Connection is the connection string's shape, with no password.
	Connection string `json:"connection"`
}
