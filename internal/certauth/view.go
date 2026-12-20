package certauth

import (
	"github.com/moriyoshi/wei/api"
)

func constraintsView(c Constraints) api.CertConstraints {
	return api.CertConstraints{PermittedDNS: nonNil(c.PermittedDNS), PermittedIP: nonNil(c.PermittedIP), ExcludedDNS: nonNil(c.ExcludedDNS), ExcludedIP: nonNil(c.ExcludedIP)}
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func rootView(purpose, issuerPurpose string, root, issuer CertInfo) *api.CertRoot {
	ic := constraintsView(issuer.Constraints)
	return &api.CertRoot{Purpose: purpose, Fingerprint: root.Fingerprint, Subject: root.Subject, NotBefore: root.NotBefore, NotAfter: root.NotAfter, Certificate: root.PEM,
		Constraints: constraintsView(root.Constraints),
		Issuer:      &api.CertIssuer{Purpose: issuerPurpose, Fingerprint: issuer.Fingerprint, Subject: issuer.Subject, NotBefore: issuer.NotBefore, NotAfter: issuer.NotAfter, Constraints: &ic}}
}

// View is an authority as the API says it: the two roots' certificates and their issuers' data, no key.
func View(i Info) api.CertAuthority {
	if !i.Present {
		return api.CertAuthority{}
	}
	return api.CertAuthority{Present: true, Zone: i.Zone, PeerRange: i.PeerRange,
		Environment: rootView(api.CertCAEnvironment, "internal", i.EnvCA, i.Internal),
		Inspection:  rootView(api.CertCAInspection, "inspection", i.InspectionCA, i.Issuer)}
}

// IssuedOf is a line of the issuance log as the API says it.
func IssuedOf(e Entry) api.CertIssued {
	ci := api.CertIssued{At: e.At, Kind: e.Kind, Name: e.Name, Names: e.Names, Machine: e.Machine, Serial: e.Serial, By: e.By, Detail: e.Detail}
	if !e.NotAfter.IsZero() {
		na := e.NotAfter
		ci.NotAfter = &na
	}
	return ci
}
