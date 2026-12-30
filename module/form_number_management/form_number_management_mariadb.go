package form_number_management

import (
	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases/db"
)

// The  RETURNING clause need using modern MariaDB versions (10.5+) ,
//
// MariaDB evaluates the assignments of ON DUPLICATE KEY UPDATE left to right, and an expression sees the
// columns already assigned before it. last_sequence is therefore assigned first, while last_year and
// last_month still hold the stored month; assigned after them, the CASE compared the new month with itself
// and a RESET_PER_MONTH counter never started again (BUG-029).
//
// MariaDB has no schemas, so the table has the name that dxlib gives it: one name with the dot in it, in the database of
// the connection (BUG-086).
func (fnm *DxmFormNumberManagement) getMariaDBQuery() string {
	return `
        INSERT INTO ` + db.QualifyTableNameForExec(base.DXDatabaseTypeMariaDB, "form_number_management.form_number_counters") + ` (nameid, last_year, last_month, last_sequence)
        VALUES (?, ?, ?, 1)
        ON DUPLICATE KEY UPDATE
            last_sequence = CASE 
                WHEN type = 'RESET_PER_MONTH' THEN
                    CASE 
                        WHEN last_year = ? AND last_month = ? 
                        THEN last_sequence + 1
                        ELSE 1
                    END
                WHEN type = 'CONTINUOUS' THEN
                    last_sequence + 1
                ELSE last_sequence + 1
            END,
            last_year = VALUES(last_year),
            last_month = VALUES(last_month),
            updated_at = NOW()
        RETURNING type, template, prefix, last_year, last_month, last_sequence, updated_at
    `
}
