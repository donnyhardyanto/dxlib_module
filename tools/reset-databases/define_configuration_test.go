package resetdatabases

import (
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/configuration"
	"github.com/donnyhardyanto/dxlib/utils"
)

// The settings phase of the tool without Config.Framework names a missing or malformed setting instead of
// panicking, in Run's and RunNoVault's version alike.
func TestDefineConfigurationNamesAMissingSetting(t *testing.T) {
	saved := configuration.Manager.Configurations
	t.Cleanup(func() { configuration.Manager.Configurations = saved })
	t.Setenv("EXAMPLE_IS_DEV", "true")
	t.Setenv("EXAMPLE_RESET_DELETE_AND_CREATE_DB", "true")
	t.Cleanup(func() { isDev, deleteAndCreateDb, bypassConfirmation = false, false, false })

	conf := func(data utils.JSON) *configuration.DXConfiguration {
		return &configuration.DXConfiguration{Data: &data}
	}
	cases := map[string]struct {
		configurations map[string]*configuration.DXConfiguration
		redisOff       bool
	}{
		"storage": {configurations: map[string]*configuration.DXConfiguration{}},
		`"app"`: {configurations: map[string]*configuration.DXConfiguration{
			"storage": conf(utils.JSON{"other": utils.JSON{}}),
		}},
		"database_type": {configurations: map[string]*configuration.DXConfiguration{
			"storage": conf(utils.JSON{"app": utils.JSON{"database_type": 7}}),
		}},
		"redis": {redisOff: true, configurations: map[string]*configuration.DXConfiguration{
			"storage": conf(utils.JSON{}),
			"redis":   conf(utils.JSON{"cache": "not an object"}),
		}},
	}
	for want, c := range cases {
		for name, define := range map[string]func(*Config) error{"Run": defineConfiguration, "RunNoVault": defineConfigurationNoVault} {
			t.Run(name+" "+want, func(t *testing.T) {
				configuration.Manager.Configurations = c.configurations
				cfg := &Config{ProjectName: "example", EnvVarPrefix: "EXAMPLE", DisableRedisConnections: c.redisOff,
					Databases: []DatabaseConfig{{NameId: "app"}}}
				if c.redisOff {
					cfg.Databases = nil
				}
				var err error
				func() {
					defer func() {
						if p := recover(); p != nil {
							t.Fatalf("panicked: %v", p)
						}
					}()
					err = define(cfg)
				}()
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("got %v, want an error naming %s", err, want)
				}
			})
		}
	}
}
