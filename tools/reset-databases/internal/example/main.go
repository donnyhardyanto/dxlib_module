// Command example is the smallest project part of the reset framework: a Config value and a Run call, with
// its migrations and seed embedded. The tests build it and run it from an empty folder.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"os"

	resetdb "github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases"
)

//go:embed migrations/*.sql
var migrations embed.FS

//go:embed seed
var seed embed.FS

func main() {
	m, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	resetdb.RunNoVault(&resetdb.Config{
		ProjectName:      "example",
		ConfirmationKey1: "RESET",
		ConfirmationKey2: "EXAMPLE",
		EnvVarPrefix:     "EXAMPLE",
		Databases:        []resetdb.DatabaseConfig{{NameId: "app", Migrations: m}},
		Framework: &resetdb.Framework{
			Release:     "example 1.0.0",
			SeedVersion: "1",
			Seed:        seed,
			// The alarm channel of this example is stderr, one JSON line per warning.
			Alarm: func(_ context.Context, w resetdb.Warning) error {
				return json.NewEncoder(os.Stderr).Encode(w)
			},
		},
	})
}
