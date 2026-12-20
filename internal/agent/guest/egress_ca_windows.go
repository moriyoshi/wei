//go:build windows

package guest

import (
	"crypto/sha1" //nolint:gosec // the thumbprint is how Windows names a certificate in a store; it is not a security use
	"crypto/x509"
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func init() { extraCapabilities = append(extraCapabilities, api.CapEgressCA, api.CapEgressEnvCA) }

// winCAStore puts the certificate in the machine's "Trusted Root Certification Authorities" store (the local machine's ROOT store)
// through the certificate store functions of crypt32, in Go with no native code, and takes it out by its thumbprint. Programs that
// use the system's store (Edge, Chrome, .NET, WinHTTP, WinINet, curl.exe with schannel) trust it; Firefox and programs with a
// store of their own do not. UNPROVEN: written from the documentation, never run on a Windows (the logic above it is tested).
type winCAStore struct{}

func newCAStore(root string) caStore {
	if root != "" {
		return nil // the tests that give the agent a directory run on Linux
	}
	return winCAStore{}
}

const winRootStore = "ROOT"

func openRoot() (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(winRootStore)
	if err != nil {
		return 0, err
	}
	return windows.CertOpenStore(windows.CERT_STORE_PROV_SYSTEM, 0, 0, windows.CERT_SYSTEM_STORE_LOCAL_MACHINE, uintptr(unsafe.Pointer(name)))
}

func (winCAStore) Install(name string, cert *x509.Certificate, certPEM []byte) ([]string, []string, error) {
	store, err := openRoot()
	if err != nil {
		return nil, nil, fmt.Errorf("open the machine's Root store: %w", err)
	}
	defer windows.CertCloseStore(store, 0)
	der := cert.Raw
	ctx, err := windows.CertCreateCertificateContext(windows.X509_ASN_ENCODING, &der[0], uint32(len(der)))
	if err != nil {
		return nil, nil, fmt.Errorf("read the certificate: %w", err)
	}
	defer windows.CertFreeCertificateContext(ctx)
	if err := windows.CertAddCertificateContextToStore(store, ctx, windows.CERT_STORE_ADD_REPLACE_EXISTING, nil); err != nil {
		return nil, nil, fmt.Errorf("add the certificate to the Root store: %w", err)
	}
	return []string{"Windows machine store: Trusted Root Certification Authorities"}, []string{"Firefox and programs with a trust store of their own do not use it"}, nil
}

func (winCAStore) Remove(name string, cert *x509.Certificate) error {
	if cert == nil {
		return nil // without the record there is no thumbprint to look for
	}
	store, err := openRoot()
	if err != nil {
		return fmt.Errorf("open the machine's Root store: %w", err)
	}
	defer windows.CertCloseStore(store, 0)
	sum := sha1.Sum(cert.Raw) //nolint:gosec // see above
	blob := windows.CryptHashBlob{Size: uint32(len(sum)), Data: &sum[0]}
	var prev *windows.CertContext
	for {
		found, err := windows.CertFindCertificateInStore(store, windows.X509_ASN_ENCODING, 0, windows.CERT_FIND_SHA1_HASH, unsafe.Pointer(&blob), prev)
		if err != nil || found == nil {
			return nil // not there (CertFindCertificateInStore fails with CRYPT_E_NOT_FOUND)
		}
		// CertDeleteCertificateFromStore frees the context it is given.
		if err := windows.CertDeleteCertificateFromStore(found); err != nil {
			return fmt.Errorf("remove the certificate from the Root store: %w", err)
		}
		prev = nil
	}
}

// RemoveEgressCA puts back what the agent changed in the Root store: `wei-agent uninstall` calls it.
func RemoveEgressCA(stateDir string) error {
	insp, env := newEgressCAManagers(stateDir, nil, winCAStore{})
	_, e1 := insp.remove()
	_, e2 := env.remove()
	return errors.Join(e1, e2)
}
