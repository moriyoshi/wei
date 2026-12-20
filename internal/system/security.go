package system

import (
	"os"

	"github.com/lxc/incus-os/incus-osd/api"
)

// efiSecureBootVar is the EFI global-variable GUID's SecureBoot entry. Its
// first four bytes are attributes; the fifth is the value.
const efiSecureBootVar = "sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c"

func (h *Host) secureBootEnabled() bool {
	b, err := os.ReadFile(h.path(efiSecureBootVar))
	return err == nil && len(b) >= 5 && b[4] == 1
}

func (h *Host) tpmPresent() bool {
	for _, p := range []string{"sys/class/tpm/tpm0", "dev/tpm0"} {
		if _, err := os.Stat(h.path(p)); err == nil {
			return true
		}
	}
	return false
}

// Security reports the host's security state truthfully. This is not
// IncusOS: no measured boot, no TPM-sealed disk encryption and no verified
// system image exist here, so the system is never reported as trusted, even
// on a host that happens to have Secure Boot on.
func (h *Host) Security() api.SystemSecurity {
	name := "this system"
	if rel, err := h.Release(); err == nil && rel.PrettyName != "" {
		name = rel.PrettyName
	}
	tpm := api.TPMStatus("none")
	if h.tpmPresent() {
		// There is a TPM, but nothing here seals keys to it.
		tpm = "unused"
	}
	return api.SystemSecurity{
		Config: api.SystemSecurityConfig{EncryptionRecoveryKeys: []string{}},
		State: api.SystemSecurityState{
			EncryptedVolumes: []api.SystemSecurityEncryptedVolume{},
			// There are no recovery keys, so none is unretrieved. Reporting false
			// would make `incus admin os info` warn about keys that don't exist.
			EncryptionRecoveryKeysRetrieved: true,
			PoolRecoveryKeys:                map[string]string{},
			SecureBootCertificates:          []api.SystemSecuritySecureBootCertificate{},
			SecureBootEnabled:               h.secureBootEnabled(),
			SystemStateIsTrusted:            false,
			SystemStateStatus: "not trusted: " + name + " is not IncusOS, and no TPM-bound or " +
				"Secure Boot-verified system state is maintained",
			TPMStatus: tpm,
		},
	}
}
