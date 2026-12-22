// Package sona defines the untrusted browser observation contract shared by
// Core and Platform. A valid message never authenticates an amoCRM account.
package sona

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/sk1fy/amocrm-pro/internal/apicontract"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

const (
	ProductCode  = "sona_a5x"
	PublicPath   = apicontract.SonaEventsPath
	InternalPath = "/internal/platform/v1/external-widgets/" + ProductCode + "/events"
	StatusPath   = "/internal/platform/v1/external-widgets/" + ProductCode + "/status"
	MaxBody      = 2 << 20
)

type Config struct {
	Enabled        bool
	Origins, Zones []string
	CatalogVersion string
	WidgetCodes    []string
}

func LoadConfig(getenv func(string) string) (Config, error) {
	var cfg Config
	if value := getenv("SONA_ENABLED"); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return cfg, errors.New("invalid SONA_ENABLED")
		}
		cfg.Enabled = enabled
	}
	csv := func(key string) []string {
		raw := strings.TrimSpace(getenv(key))
		if raw == "" {
			return nil
		}
		fields := strings.Split(raw, ",")
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		return fields
	}
	cfg.Origins = csv("SONA_ALLOWED_ORIGINS")
	cfg.Zones = csv("SONA_ALLOWED_ZONES")
	cfg.WidgetCodes = csv("SONA_WIDGET_CODES")
	cfg.CatalogVersion = getenv("SONA_CATALOG_VERSION")
	return cfg, nil
}

type Policy struct {
	origins, zones, codes map[string]bool
	catalogVersion        string
}

var domainPattern = regexp.MustCompile(`^https://[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.(amocrm\.ru|amocrm\.com|kommo\.com|amocrm\.test)$`)

func NewPolicy(cfg Config) (*Policy, error) {
	if !cfg.Enabled {
		return &Policy{}, nil
	}
	if len(cfg.Origins)+len(cfg.Zones) == 0 {
		return nil, errors.New("Sona requires explicit origins or amoCRM zones")
	}
	if !cleanString(cfg.CatalogVersion) || !serviceapi.ValidPublicWidgetCodes(cfg.WidgetCodes) {
		return nil, errors.New("invalid Sona widget catalog version or codes")
	}
	p := &Policy{origins: make(map[string]bool), zones: make(map[string]bool), codes: make(map[string]bool), catalogVersion: cfg.CatalogVersion}
	for _, origin := range cfg.Origins {
		if !domainPattern.MatchString(origin) {
			return nil, errors.New("invalid SONA_ALLOWED_ORIGINS entry")
		}
		p.origins[origin] = true
	}
	for _, zone := range cfg.Zones {
		switch zone {
		case "amocrm.ru", "amocrm.com", "kommo.com":
			p.zones[zone] = true
		default:
			return nil, errors.New("invalid SONA_ALLOWED_ZONES entry")
		}
	}
	for _, code := range cfg.WidgetCodes {
		p.codes[code] = true
	}
	return p, nil
}

func (p *Policy) AllowsOrigin(origin string) bool {
	if p == nil || len(origin) > len("https://")+253 {
		return false
	}
	if p.origins[origin] {
		return true
	}
	match := domainPattern.FindStringSubmatch(origin)
	return len(match) == 2 && p.zones[match[1]]
}
