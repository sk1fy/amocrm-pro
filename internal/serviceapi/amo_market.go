package serviceapi

import "regexp"

const MaxPublicWidgetCodes = 4000

var publicWidgetCode = regexp.MustCompile(`^[a-z0-9_-]{1,100}$`)

func ValidPublicWidgetCodes(codes []string) bool {
	if len(codes) == 0 || len(codes) > MaxPublicWidgetCodes {
		return false
	}
	seen := make(map[string]bool, len(codes))
	for _, code := range codes {
		if !publicWidgetCode.MatchString(code) || seen[code] {
			return false
		}
		seen[code] = true
	}
	return true
}
