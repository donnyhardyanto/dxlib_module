// Package rowbool reads a boolean column of a database row. dxlib gives it as a Go bool on PostgreSQL and SQL Server, and
// as a number on MariaDB and Oracle, which have no boolean type; a column of text holds it as text.
package rowbool

import (
	"github.com/donnyhardyanto/dxlib/errors"
	"github.com/donnyhardyanto/dxlib/utils"
)

// Read gives the boolean in a column of row. NULL is false. A row that went through JSON, as in a session, has its numbers
// as float64. The error names the column when the row does not have it, or when its value does not say true or false.
func Read(row utils.JSON, column string) (bool, error) {
	value, isThere := row[column]
	if isThere && value == nil {
		return false, nil
	}
	if number, ok := value.(float64); ok {
		return number != 0, nil
	}
	b, err := utils.ConvertToBoolFromKV(row, column)
	return b, errors.Wrapf(err, "the column %s does not say true or false", column)
}
