// Package config reads and validates deployment settings from the environment.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
)

// MinSecretLength is the shortest accepted setup secret.
const MinSecretLength = 12

// Config holds settings that cannot change while the application runs.
type Config struct {
	Addr      string
	ConfigDir string
	MediaDir  string
	// DestinationID, if set, must match the contents of the marker file on the media
	// drive. Otherwise the user chooses the folder in the application.
	DestinationID string
	// SetupSecret, if not empty, is needed to create the administrator account.
	SetupSecret string
	// NoLogin lets everyone who can reach the application use it.
	NoLogin bool
	// TrustedProxies may set X-Forwarded-For and X-Forwarded-Proto.
	TrustedProxies []netip.Prefix
}

// Load reads the configuration through getenv and reports every problem at once.
func Load(getenv func(string) string) (Config, error) {
	get := func(name, fallback string) string {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v
		}
		return fallback
	}
	c := Config{
		Addr:          get("MEDIA_DEPOT_ADDR", ":8080"),
		ConfigDir:     filepath.Clean(get("MEDIA_DEPOT_CONFIG_DIR", "/config")),
		MediaDir:      filepath.Clean(get("MEDIA_DEPOT_MEDIA_DIR", "/media")),
		DestinationID: get("MEDIA_DEPOT_DESTINATION_ID", ""),
		SetupSecret:   get("MEDIA_DEPOT_SETUP_SECRET", ""),
	}

	var problems []error
	if c.SetupSecret != "" && len(c.SetupSecret) < MinSecretLength {
		problems = append(problems, fmt.Errorf("MEDIA_DEPOT_SETUP_SECRET must have at least %d characters", MinSecretLength))
	}
	switch auth := get("MEDIA_DEPOT_AUTH", "login"); auth {
	case "login":
	case "none":
		c.NoLogin = true
	default:
		problems = append(problems, fmt.Errorf("MEDIA_DEPOT_AUTH must be login or none, not %q", auth))
	}
	if len(c.DestinationID) > 200 {
		problems = append(problems, errors.New("MEDIA_DEPOT_DESTINATION_ID is too long"))
	}
	for _, text := range strings.FieldsFunc(getenv("MEDIA_DEPOT_TRUSTED_PROXIES"), func(r rune) bool { return r == ',' || r == ' ' }) {
		prefix, err := netip.ParsePrefix(text)
		if err != nil {
			addr, addrErr := netip.ParseAddr(text)
			if addrErr != nil {
				problems = append(problems, fmt.Errorf("MEDIA_DEPOT_TRUSTED_PROXIES: %q is not an IP address or range", text))
				continue
			}
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		c.TrustedProxies = append(c.TrustedProxies, prefix)
	}
	if info, err := os.Stat(c.ConfigDir); err != nil || !info.IsDir() {
		problems = append(problems, fmt.Errorf("the config folder %s does not exist; mount it into the container", c.ConfigDir))
	}
	return c, errors.Join(problems...)
}
