package config

import (
	"net/netip"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	env := map[string]string{"MEDIA_DEPOT_CONFIG_DIR": t.TempDir(), "MEDIA_DEPOT_DESTINATION_ID": " x ", "MEDIA_DEPOT_TRUSTED_PROXIES": "10.0.0.1, 172.16.0.0/12"}
	c, err := Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":8080" || c.DestinationID != "x" || len(c.TrustedProxies) != 2 || !c.TrustedProxies[1].Contains(netip.MustParseAddr("172.20.0.1")) {
		t.Errorf("%+v", c)
	}
	if c.NoLogin {
		t.Error("the login is off by default")
	}
	env["MEDIA_DEPOT_AUTH"] = "none"
	if c, err = Load(func(k string) string { return env[k] }); err != nil || !c.NoLogin {
		t.Errorf("MEDIA_DEPOT_AUTH=none: %+v, %v", c, err)
	}
	env = map[string]string{"MEDIA_DEPOT_AUTH": "off", "MEDIA_DEPOT_CONFIG_DIR": "/does/not/exist", "MEDIA_DEPOT_SETUP_SECRET": "short", "MEDIA_DEPOT_TRUSTED_PROXIES": "proxy"}
	_, err = Load(func(k string) string { return env[k] })
	for _, want := range []string{"does not exist", "SETUP_SECRET", "MEDIA_DEPOT_AUTH", "TRUSTED_PROXIES"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}
