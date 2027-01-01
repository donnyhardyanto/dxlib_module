package form_number_management

import (
	"context"

	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

// nextOracleRow takes the next number of the counter and gives its row.
//
// Oracle gives the values of a changed row only to out binds (RETURNING ... INTO), and the releases before 23ai do not have
// that for MERGE. So the statements run in one transaction: the UPDATE locks the row until the commit, and the SELECT then
// reads the number that this transaction took.
func (fnm *DxmFormNumberManagement) nextOracleRow(ctx context.Context, nameid string, year, month int) (rows []utils.JSON, err error) {
	const (
		next = `
UPDATE form_number_management.form_number_counters
SET last_year = :year,
    last_month = :month,
    last_sequence = CASE
        WHEN type <> 'RESET_PER_MONTH' OR (last_year = :year AND last_month = :month) THEN last_sequence + 1
        ELSE 1
    END,
    updated_at = CURRENT_TIMESTAMP
WHERE nameid = :nameid`
		create = `
INSERT INTO form_number_management.form_number_counters (nameid, last_year, last_month, last_sequence)
VALUES (:nameid, :year, :month, 0)`
		read = `
SELECT type, template, prefix, last_year, last_month, last_sequence, updated_at
FROM form_number_management.form_number_counters
WHERE nameid = :nameid`
	)
	counter := utils.JSON{"nameid": nameid}
	counterAndMonth := utils.JSON{"nameid": nameid, "year": year, "month": month}
	err = enginesql.Transaction(ctx, fnm.FormNumberCounter.Database, func(q enginesql.Queries) error {
		changed, err := q.Exec(ctx, next, counterAndMonth)
		if err != nil {
			return err
		}
		if changed == 0 {
			// Another caller can make the same counter at the same time. Oracle then waits for its commit and gives a
			// duplicate key, and the UPDATE finds the row.
			if _, err = q.Exec(ctx, create, counterAndMonth); err != nil && !databases.IsDuplicateKeyError(err) {
				return err
			}
			if _, err = q.Exec(ctx, next, counterAndMonth); err != nil {
				return err
			}
		}
		rows, err = q.Rows(ctx, read, counter)
		return err
	})
	return rows, err
}
