package baseline

import "strings"

// maskKeep is how many trailing characters stay visible. Four is enough to let
// an operator match a physical label without exposing the whole identifier.
const maskKeep = 4

// RedactString masks all but the last maskKeep characters. Short values are
// fully masked so that a 4-character serial does not leak entirely.
func RedactString(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Already-redacted values are left alone so redaction is idempotent.
	if strings.HasPrefix(s, "****") {
		return s
	}
	r := []rune(s)
	if len(r) <= maskKeep {
		return strings.Repeat("*", len(r))
	}
	return "****" + string(r[len(r)-maskKeep:])
}

// RedactMAC keeps the OUI (first three octets) masked but preserves the last
// two octets, which is enough to match a cable label. The full address is never
// emitted because the OUI alone can identify a vendor fleet.
func RedactMAC(mac string) string {
	mac = strings.TrimSpace(mac)
	if mac == "" || strings.HasPrefix(mac, "****") {
		return mac
	}
	parts := strings.Split(mac, ":")
	if len(parts) != 6 {
		return RedactString(mac)
	}
	return "**:**:**:" + strings.Join(parts[3:], ":")
}

// redactBaseline applies masking to every identifier-bearing field in place.
func redactBaseline(b *Baseline) {
	for i := range b.Memory.DIMMs {
		b.Memory.DIMMs[i].Serial = RedactString(b.Memory.DIMMs[i].Serial)
	}
	for i := range b.Net {
		b.Net[i].MAC = RedactMAC(b.Net[i].MAC)
	}
}
