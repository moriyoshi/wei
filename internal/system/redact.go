package system

import "regexp"

// The daemon's own secrets are login tokens (carried in a URL fragment and
// then a JSON field), session tokens and the Authorization header. Log
// lines and process command lines can echo any of them, and the debug
// endpoints hand text to anyone who can edit the Incus server.
var redactions = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?(?:bearer|basic)\s+)[^\s"']+`), "${1}[redacted]"},
	{regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`), "${1}[redacted]"},
	{regexp.MustCompile(`(?i)((?:login|session|access|refresh|api|auth)?[_-]?(?:token|secret|password|passwd|ticket|private[_-]?key)["']?\s*[:=]\s*["']?)[^\s"',;&}]+`), "${1}[redacted]"},
	{regexp.MustCompile(`(?i)([#?&](?:token|ticket|secret)=)[^\s"'&]+`), "${1}[redacted]"},
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`), "[redacted private key]"},
}

// Redact removes anything that looks like a credential from text that is
// about to leave the host.
func Redact(s string) string {
	if s == "" {
		return s
	}
	for _, r := range redactions {
		s = r.re.ReplaceAllString(s, r.with)
	}
	return s
}

// redactValue applies Redact to strings inside decoded JSON.
func redactValue(v any) any {
	switch x := v.(type) {
	case string:
		return Redact(x)
	case []any:
		for i := range x {
			x[i] = redactValue(x[i])
		}
	case map[string]any:
		for k, e := range x {
			x[k] = redactValue(e)
		}
	}
	return v
}
