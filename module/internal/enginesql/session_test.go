package enginesql

import (
	"fmt"
	"testing"
)

func TestOracleObjectOfAStatement(t *testing.T) {
	for statement, want := range map[string]string{
		"CREATE OR REPLACE TRIGGER \"GENERAL\".\"item_M\" BEFORE INSERT ON x":  "GENERAL.item_M [TRIGGER]",
		"-- A rule;\n/* of\nitems */ create trigger item_m before insert on x": ".ITEM_M [TRIGGER]",
		"CREATE FUNCTION general.price(n INTEGER) RETURN INTEGER IS":           "GENERAL.PRICE [FUNCTION]",
		"CREATE OR REPLACE NONEDITIONABLE PROCEDURE p IS BEGIN NULL; END;":     ".P [PROCEDURE]",
		"CREATE OR REPLACE /* new */ PACKAGE BODY shop . items AS":             "SHOP.ITEMS [PACKAGE BODY]",
		"CREATE PACKAGE body_shop AS":                                          ".BODY_SHOP [PACKAGE]",
		"CREATE TYPE IF NOT EXISTS item_list--all\n AS TABLE OF INTEGER":       ".ITEM_LIST [TYPE]",
		"CREATE TYPE later;":                          ".LATER [TYPE]",
		"ALTER PACKAGE shop.items COMPILE BODY":       "SHOP.ITEMS [PACKAGE PACKAGE BODY]",
		"ALTER TRIGGER item_m DISABLE":                "",
		"CREATE TABLE trigger_log (n INTEGER)":        "",
		"INSERT INTO t VALUES ('CREATE TRIGGER x y')": "",
		"BEGIN NULL; END;":                            "",
	} {
		got := ""
		if o, ok := oracleObjectOf(statement); ok {
			got = fmt.Sprintf("%s.%s %v", o.owner, o.name, o.types)
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", statement, got, want)
		}
	}
}
