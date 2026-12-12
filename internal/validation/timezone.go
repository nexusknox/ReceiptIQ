package validation

import (
	"strings"
	"time"

	// Embed the IANA time zone database so zones resolve on hosts without
	// one (notably Windows).
	_ "time/tzdata"
)

// IsTimezone reports whether name is a loadable IANA time zone such as
// "Africa/Nairobi" or "UTC". "Local" is rejected because it depends on the
// server rather than the user.
func IsTimezone(name string) bool {
	if name == "" || name == "Local" || len(name) > 64 || strings.ContainsAny(name, " \\") {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

// CommonTimezones are offered as suggestions in forms. Any valid IANA zone
// is accepted.
var CommonTimezones = []string{
	"UTC",
	"Africa/Nairobi",
	"Africa/Kampala",
	"Africa/Dar_es_Salaam",
	"Africa/Kigali",
	"Africa/Addis_Ababa",
	"Africa/Lagos",
	"Africa/Accra",
	"Africa/Cairo",
	"Africa/Johannesburg",
	"Europe/London",
	"Europe/Paris",
	"Europe/Berlin",
	"America/New_York",
	"America/Chicago",
	"America/Denver",
	"America/Los_Angeles",
	"America/Sao_Paulo",
	"Asia/Dubai",
	"Asia/Kolkata",
	"Asia/Singapore",
	"Asia/Tokyo",
	"Australia/Sydney",
}
