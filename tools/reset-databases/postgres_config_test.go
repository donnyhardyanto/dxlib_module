package resetdatabases

import "testing"

// The TLS settings are planned for the host of the settings, never for the default host, and no connection is made.
func TestPostgresConfigKeepsTLSForTheHost(t *testing.T) {
	for _, k := range []string{"PGHOST", "PGPORT", "PGSSLMODE", "PGSSLROOTCERT", "PGSSLNEGOTIATION", "PGSERVICE", "PGSERVICEFILE"} {
		t.Setenv(k, "")
	}
	const host = "db.example.test"
	for _, c := range []struct {
		options       string
		tls, verify   bool
		plainFallback bool
		wantFallbacks int
	}{
		{options: "sslmode=verify-full", tls: true, verify: true},
		{options: "sslmode=require", tls: true},
		{options: "sslmode=prefer", tls: true, plainFallback: true, wantFallbacks: 1},
		{options: "", tls: true, plainFallback: true, wantFallbacks: 1}, // libpq's default is prefer
		{options: "sslmode=disable"},
	} {
		cfg, err := postgresConfig(host, "6543", "app", `pass 'with' \ quotes`, "appdb", c.options)
		if err != nil {
			t.Fatalf("%q: %v", c.options, err)
		}
		if cfg.Host != host || cfg.Port != 6543 || cfg.User != "app" || cfg.Password != `pass 'with' \ quotes` || cfg.Database != "appdb" {
			t.Errorf("%q: host %s port %d user %s database %s", c.options, cfg.Host, cfg.Port, cfg.User, cfg.Database)
		}
		if (cfg.TLSConfig != nil) != c.tls {
			t.Errorf("%q: TLS %v, want %v", c.options, cfg.TLSConfig != nil, c.tls)
		}
		if c.tls && cfg.TLSConfig.ServerName != host {
			t.Errorf("%q: ServerName %q, want %q", c.options, cfg.TLSConfig.ServerName, host)
		}
		if c.verify && cfg.TLSConfig.InsecureSkipVerify {
			t.Errorf("%q: the certificate is not checked", c.options)
		}
		if len(cfg.Fallbacks) != c.wantFallbacks {
			t.Fatalf("%q: %d fallbacks, want %d", c.options, len(cfg.Fallbacks), c.wantFallbacks)
		}
		for _, f := range cfg.Fallbacks {
			if f.Host != host || f.Port != 6543 || (f.TLSConfig == nil) != c.plainFallback {
				t.Errorf("%q: fallback %s:%d TLS %v", c.options, f.Host, f.Port, f.TLSConfig != nil)
			}
		}
	}
}

func TestPostgresConfigAddressWinsOverTheOptions(t *testing.T) {
	t.Setenv("PGSSLMODE", "")
	cfg, err := postgresConfig("db.example.test", "5432", "app", "", "appdb", "host=elsewhere.example.test port=1 sslmode=verify-full")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "db.example.test" || cfg.Port != 5432 || cfg.TLSConfig == nil || cfg.TLSConfig.ServerName != "db.example.test" {
		t.Fatalf("host %s port %d TLS %v", cfg.Host, cfg.Port, cfg.TLSConfig != nil)
	}
	if _, err := postgresConfig("db.example.test", "not-a-port", "app", "", "appdb", ""); err == nil {
		t.Fatal("a port that is not a number was taken")
	}
}
