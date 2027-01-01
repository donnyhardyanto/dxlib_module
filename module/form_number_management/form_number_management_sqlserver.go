package form_number_management

// The sqlserver driver takes the parameters as @p1, @p2, @p3, not as ?. HOLDLOCK keeps the key locked when the counter is not
// there yet, so that two callers at the same time do not both insert it. A MERGE must end with a semicolon.
func (fnm *DxmFormNumberManagement) getSQLServerQuery() string {
	return `
        MERGE form_number_management.form_number_counters WITH (HOLDLOCK) AS target
        USING (SELECT @p1 AS nameid, @p2 AS last_year, @p3 AS last_month) AS source
        ON target.nameid = source.nameid
        WHEN MATCHED THEN
            UPDATE SET 
                last_year = source.last_year,
                last_month = source.last_month,
                last_sequence = CASE 
                    WHEN target.type = 'RESET_PER_MONTH' THEN
                        CASE 
                            WHEN target.last_year = source.last_year AND target.last_month = source.last_month 
                            THEN target.last_sequence + 1
                            ELSE 1
                        END
                    WHEN target.type = 'CONTINUOUS' THEN
                        target.last_sequence + 1
                    ELSE target.last_sequence + 1
                END,
                updated_at = GETDATE()
        WHEN NOT MATCHED THEN
            INSERT (nameid, last_year, last_month, last_sequence)
            VALUES (source.nameid, source.last_year, source.last_month, 1)
        OUTPUT inserted.type, inserted.template, inserted.prefix, 
               inserted.last_year, inserted.last_month, inserted.last_sequence, inserted.updated_at;
    `
}
