# Fixed bugs

Entries move here from [BUG_OUTSTANDING.md](BUG_OUTSTANDING.md) when fixed, newest first.

## BUG-091: a new role or user that the database refused was answered 500

- **Reported**: 2027-01-02, by a reading of the code after BUG-090.
- **Cause**: `RoleCreate`, `UserCreate`, `UserCreateV2` and `UserCreateWithoutPassword` make their rows in a transaction of their own, and
  gave the error of each insert to the caller as it was. Their checks know only some rules of the tables. A row that broke another rule
  was answered 500, which does not tell the client that its values are the reason: for example an identity number in use in `UserCreate`,
  the same loginid in two requests at the same time, or a constraint that the service added. An edit of a role answers 409 or 422.
- **Fixed**: 2027-01-02. They answer 409 `ERROR_DB_DUPLICATE_KEY` for a duplicate key and 422 `ERROR_DB_CONSTRAINT_VIOLATION` for a broken
  constraint, for each row that they make. Tests on PostgreSQL: `TestPostgresCreateRefusedByDatabase` (failed before the fix),
  `TestPostgresUserCreateIdentityNumberInUse` and `TestPostgresCreateCallbackRefusedByDatabase`.
- **Limit**: as in BUG-090, an error of a callback, and an error that the database gives at the commit (a deferred constraint), go to the
  caller as they are.

## BUG-090: with OnRoleAfterEdit a role edit answered the table row, and 500 when the database refused it

- **Reported**: 2026-12-29, when the tests ran with the dxlib code that became v1.142.0.
- **Cause**: with `OnRoleAfterEdit` set, `RoleEdit` and `RoleEditByUid` run their own copy of the steps of dxlib's `DoUpdateWithValidation`.
  dxlib v1.142.0 changed two of these steps, and the copy did not follow: it answered the row of the table and not of the view `v_role`, so a
  caller could see columns that the view leaves out, and it answered 500 for a duplicate key or a broken constraint.
- **Fixed**: 2027-01-02. The copy answers the row of the view, 409 for a duplicate key and 422 for a broken constraint. Tests:
  `TestPostgresRoleAfterEdit` and `TestPostgresRoleAfterEditRefusedByDatabase` on PostgreSQL (both failed with dxlib v1.142.0 before the
  fix).
- **Limit**: only an error of the write of the role itself gets 409 or 422. An error of the callback, and an error that the database gives at
  the commit (a deferred constraint), go to the caller as they are.

## BUG-089: a run of tools/test-activity-record.sh left the data of its databases on the computer

- **Reported**: 2027-01-01, when the disk of a computer that runs the tests was almost full.
- **Cause**: the script removed its containers with `podman rm -f`, without `-v`. The images of PostgreSQL and MariaDB keep their data in a
  volume without a name, and it stayed: 150 to 450 MB for each engine and run.
- **Fixed**: 2027-01-02. The script removes the containers with `-v`.

## BUG-088: on Oracle form_number_management.Generate gave no number

- **Reported**: 2026-12-31, by a reading of module/form_number_management.
- **Cause**: `Generate` ran a `MERGE` with `RETURNING` and no `INTO` as a query. The driver takes a `MERGE` as a statement without rows and
  refused each call with `incorrect array type`, before Oracle read it. Oracle would not give rows either: it gives the values of a changed
  row only to out binds. No test ran on Oracle.
- **Fixed**: 2027-01-02. On Oracle the counter is changed with `UPDATE`, or with `INSERT` and `UPDATE` when it is new, and read with `SELECT`, in
  one transaction. The row stays locked until the commit, so two callers never get the same number. Test: `TestEngineFormNumberCounter`, run
  by `tools/test-activity-record.sh` on Oracle 23.26 (failed before the fix). No test ran on an older release.

## BUG-087: on SQL Server form_number_management.Generate gave no number

- **Reported**: 2026-12-31, by a reading of module/form_number_management.
- **Cause**: the query had a `MERGE` inside a `WITH` part, which SQL Server does not take, and `?` for its parameters, which the `sqlserver`
  driver sends as it is. Each call failed with `Incorrect syntax near the keyword 'MERGE'` and `Incorrect syntax near '?'`. No test ran on SQL
  Server.
- **Fixed**: 2027-01-02. The query is one `MERGE` that gives the row with `OUTPUT`, with `@p1`, `@p2` and `@p3`. `HOLDLOCK` lets one caller at a
  time make a new counter. Test: `TestEngineFormNumberCounter`, run by `tools/test-activity-record.sh` on SQL Server 2022 (failed before the
  fix).

## BUG-086: on MariaDB two parts of the module named their tables in another way than dxlib

- **Reported**: 2026-12-30, by a reading of the code after BUG-085.
- **Cause**: MariaDB has no schemas, and dxlib names a table of a schema there with one name that has the dot in it, in the database of the
  connection: `` `user_management.role` ``. `OrganizationIdsFragment`, `RoleNamesTextFragment` and `RoleNameidsTextFragment` of
  `module/user_management`, and `Generate` of `module/form_number_management`, wrote `user_management.role` and
  `form_number_management.form_number_counters` without the backticks. MariaDB then looks in a database with the name `user_management` or
  `form_number_management`, and a service with one set of tables got error 1146. The tests did not show it: one made a database
  `user_management` of its own, the others used a database with the name `form_number_management`.
- **Fixed**: 2026-12-30. Both parts take the names from `QualifyTableNameForExec` of dxlib. Tests:
  `TestMariaDBFragmentsLeaveOutWhatWasTakenAway`, `TestMariaDBContinuousKeepsCounting` and `TestMariaDBResetPerMonthStartsAgainInANewMonth` on
  MariaDB, now with one set of tables in a database with another name; `TestMariaDBFragmentsNameTheTablesAsDxlibDoes` and
  `TestMariaDBQueryNamesTheTableAsDxlibDoes` without a database.

## BUG-085: is_deleted was read as a Go bool only, which MariaDB and Oracle do not give

- **Reported**: 2026-12-30, by a reading of the code after BUG-081.
- **Cause**: dxlib gives a boolean column as a number on MariaDB and Oracle. There `UserDelete`, `UserSuspend`, `UserActivate` and
  `UserUndelete` stopped with `USER_IS_DELETED_NOT_FOUND` for each user. `module/self` took a deleted organization as not deleted when its
  status did not say `DELETED`. The menu handlers and the edit of a role had the same reading, without an effect: the menu handlers need
  PostgreSQL, and the edit of a role does not find a deleted role.
- **Fixed**: 2026-12-30. All of them read the column as a boolean, a number or a text; NULL is false. When `is_deleted` of an organization
  says something else, the sign-in or the request gets 503, and the log names the column. Without the column, the status decides, as before.
  Tests: `TestMariaDBUserStateHandlers` on MariaDB, `TestADeletedOrganizationForEachTypeOfABoolean`,
  `TestADeletedMarkOfAnOrganizationThatCannotBeRead`, `TestAnOrganizationWithoutADeletedMark`, `TestRowIsDeletedReadsEachTypeOfABoolean`,
  `TestTheMenuSeesADeletedPrivilegeAsANumber`.
- **Limit**: the tests of the organization use a number and a text column on PostgreSQL. No test ran on Oracle.

## BUG-084: two runs of five other test scripts on one computer could not go at once

- **Reported**: 2026-12-30, by a reading of the scripts after BUG-078. Two runs of each script at the same time then showed it: one stopped
  with exit 125 or 126, on Linux with `Failed to bind port` and `Address already in use`.
- **Cause**: `tools/test-valkey.sh`, `test-mariadb.sh`, `test-openbao.sh`, `test-seaweedfs.sh` and `test-credentials.sh` gave their
  containers fixed ports of the host, unless the port variables named other ones.
- **Fixed**: 2026-12-30. Podman takes free ports for each run, and the scripts read them with `podman port`, as `test-postgres.sh` does. The
  port variables still set fixed ports. The examples in the comments of the tests name no fixed port of these scripts any more. Test: two
  runs of each script started at once, with all their tests, on macOS, and on Linux too except `test-credentials.sh`.

## BUG-083: a new password ended no session of module/self

- **Reported**: 2026-12-30, by a reading of module/self and module/user_management.
- **Cause**: `SelfPasswordChange`, `SelfPasswordChangeV2` and `UserResetPassword` stored the new password and did nothing with the live
  sessions, so a person with a stolen session key kept the access.
- **Fixed**: 2026-12-30. A session holds the id of the password that it was made with, in `user_password_id`. The three handlers raise the
  privilege version of the user before the commit and after it, and the reload of a session with a lower id than the one of now ends the
  session, with 401. The session that made an own change gets the new id and goes on. A sign-in that checked the old password just before
  the change gets no session. Tests: `TestANewPasswordEndsTheOtherSessionsOfTheUser`, `TestANewPasswordKeepsTheSessionThatMadeIt`,
  `TestASessionWithoutAPasswordIdEndsWithANewPassword`, `TestSelfLoginTokenRefusesASessionOfAnEarlierPassword`,
  `TestASignInWithTheOldPasswordDuringAChangeGetsNoSession`, `TestANewPasswordIsRefusedWhenTheSessionsCannotEnd`.
- **Limit**: with `OnAuthenticateUser` the module does not know which password the service checked, so a sign-in during the change can get
  a session. A session from before the upgrade has no id: it ends at the first change of the user's rights too, and `SelfLoginToken` keeps it
  when the password changes while that request runs. The sessions of `module/session` are not covered; `RevokeAll` of its store ends them.

## BUG-082: a user from a file without a role_id got the role with the id 1

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `doUserCreate`, which `UserCreateBulk` calls for each line, had the default role 1. Where the role of the superadmin was made
  first, the user got each privilege. `CallerMustHoldGivenPrivileges` stopped it only for a caller without these privileges.
- **Fixed**: 2026-12-30. The line is refused with 422 `ROLE_ID_MISSING` and its number, for CSV and XLSX. The users of the lines before it
  stay. Test: `TestPostgresBulkUserWithoutARoleIdIsRefused`.

## BUG-081: nothing made a user change a password that the module made

- **Reported**: 2026-12-30, by a reading of module/self.
- **Cause**: `UserResetPassword` and `UserCreateBulk` set `must_change_password`, and `module/self` did not look at it. Only the client could.
- **Fixed**: 2026-12-30. `RefuseUntilPasswordChanged` of `DxmSelf` is new and off. With it, `MiddlewareUserLoggedAndPrivilegeCheck` answers 403
  `PASSWORD_CHANGE_REQUIRED` on an endpoint with a privilege until the password is changed. The column counts as a boolean, a number or a
  text, as MariaDB and Oracle give it. When it is missing or says something else, the sign-in or the request gets 503, and the log names the
  column. Tests: `TestAUserWhoMustChangeThePasswordCannotWorkBefore`, `TestTheRefusalUntilThePasswordChangeIsASetting`,
  `TestAMarkOfAPasswordChangeThatCannotBeRead`, `TestTheMarkOfAPasswordChangeDoesNotComeFromOnAuthenticateUser`.
- **Limit**: the tests use a number and a text column on PostgreSQL. No test ran on MariaDB or Oracle.

## BUG-080: UserCreateBulk did not call the hook of a new role membership

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `doUserCreate` gave the role and did not call `OnUserRoleMembershipAfterCreate`, as `UserCreate` and `UserCreateV2` do. A user from a
  file had a role and no row in the table of the service.
- **Fixed**: 2026-12-30. The hook runs for each line, in its transaction. Its error stops the upload there, and that user is not saved.
  Test: `TestPostgresBulkUserRunsTheRoleMembershipHook`.
- **Limit**: the hook does not get the columns of the line.

## BUG-079: a suspended organization could not read with a privilege in small letters

- **Reported**: 2026-12-30, by a reading of module/self.
- **Cause**: `MiddlewareUserLoggedAndPrivilegeCheck` knew a privilege that only reads by `LIST`, `READ`, `DOWNLOAD` and `READ_BY_` in capitals, so
  `app-a.job.read` was answered 403 `ORGANIZATION_SUSPENDED`.
- **Fixed**: 2026-12-30. In small letters the whole last part must be `read`, `list` or `download`, or start with `read_by_`, so that
  `app-a.message.mark_as_read` does not count. Capitals work as before. Test: `TestASuspendedOrganizationReadsWithEachFormOfAPrivilegeName`.

## BUG-078: two runs of tools/test-postgres.sh on one computer could not go at once

- **Reported**: 2026-12-29. Two runs at the same time on a Linux machine: one stopped with exit 126, `Failed to bind port 15432
  (Address already in use)`.
- **Cause**: the script gave its PostgreSQL container the fixed port 15432 of the host, unless `POSTGRES_TEST_PORT` named another one.
- **Fixed**: 2026-12-30. Podman takes a free port for each run, and the script reads it with `podman port`. `POSTGRES_TEST_PORT` still sets
  a fixed port. Test: two runs of the script started at once in one job, on macOS and on Linux; one of the two failed before the fix.

## BUG-077: TestRedisConnectionBacksOffAndLeavesNothingRunning failed now and then, a failed Valkey attempt left a redial for 1 s

- **Reported**: 2026-12-30. One run on a Linux machine: `goroutines grew from 4 to 6 over 12 failed attempts`. The next full run and 40
  repeats passed.
- **Cause**: `RedisConnection` tries a credential with a go-redis client of `PoolSize` 1. go-redis v8.11.5 starts a background redial
  (`ConnPool.tryDial`) when as many dials have failed as `PoolSize`, so each failed attempt started one. When it ran before the client was
  closed, it dialed the server once more and slept 1 s before it saw that the pool was closed. The test counted after 50 ms. In three
  rounds of 640 failed attempts, 0, 1 and 2 left such a goroutine after 50 ms, and none after 1.25 s, so nothing was
  left for good. An earlier change closed the client sooner, which made this rarer. The stacks of the reported run were not kept; its
  count matches two such goroutines.
- **Fixed**: 2026-12-30. The trial client has `PoolSize` 2. It dials once, so the redial does not start. The test waits up to 500 ms for the
  count to go down, below the 1 s of the redial, and prints the stacks when it does not. Tests: `TestRedisFailedProbeStartsNoRedial`
  (20 of 20 runs failed before the fix), `TestRedisConnectionBacksOffAndLeavesNothingRunning`.

## BUG-076: the filters of protected fields let a name with the table in front through

- **Reported**: 2026-12-30, by the review of BUG-061.
- **Cause**: `rowfields.IsBuiltIn` (and so `Drop` and `user_management.DropBuiltInRowFields`) and the filter of the account columns in
  `SelfProfileEdit` compared the whole name, so `organization.is_deleted` or `user.status` in `new` was not dropped. PostgreSQL refuses such
  a name in an UPDATE, and the request got a 500. No database was found where the name reaches the column; SQL Server and Oracle
  were not tested.
- **Fixed**: 2026-12-30. The last part of the name is compared, so the field is dropped, with a warning in the log. Tests: `rowfields`
  `TestIsBuiltInIgnoresCase` and `TestDrop`, `user_management` `TestDropBuiltInRowFields`, `self`
  `TestSelfProfileEditFieldsAUserCanChange`, `webapp` `TestEditIgnoresBuiltInFields`.
- **Limit**: on PostgreSQL `address.id` can also name the part `id` of a column of a composite type. It is dropped too.

## BUG-075: a caller could restore a user with more rights than the caller has

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `UserUndelete` gives a user the earlier roles back, but did not look at `CallerMustHoldGivenPrivileges`. The README named it
  as not covered. Before BUG-059 was fixed, the handler never worked, so nobody could use this.
- **Fixed**: 2026-12-30. With the setting on, the answer is 403 `PRIVILEGE_NOT_HELD_BY_CALLER` and the user stays deleted. Test:
  `TestPostgresCallerMustHoldWhatARestoredUserHas`.
- **Limit**: `UserActivate`, for a suspended user, is not covered, see the README.

## BUG-074: a deleted role got a privilege, and a role got a deleted privilege

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `RolePrivilegeCreate` did not look whether the role or the privilege is marked as deleted. A session does not leave a deleted
  privilege out, so the right worked.
- **Fixed**: 2026-12-30. The answer is 422 `ROLE_NOT_FOUND` or `PRIVILEGE_NOT_FOUND`. Tests: `TestPostgresNoNewLinkToADeletedRow`,
  `TestPostgresCallerMustHoldWhatARestoredUserHas`.
- **Limit**: a privilege that is deleted while a role has it stays in use until it is taken away from the role.

## BUG-073: a deleted user, or a user in a deleted organization, got a role

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `UserRoleMembershipCreate` looked only for the link of the organization to the role, which stays when the organization is
  deleted, and did not look at the user.
- **Fixed**: 2026-12-30. The answer is 404 `ORGANIZATION_NOT_FOUND` or `USER_NOT_FOUND`. Test: `TestPostgresNoNewLinkToADeletedRow`.

## BUG-072: a sign-out during a refresh of the session did not end it

- **Reported**: 2026-12-30, by a reading of module/self.
- **Cause**: The refresh of the rights, `SelfLoginToken` and `SelfUpdateLanguage` read the session, changed it and stored it. A session that
  was deleted between the two was stored again and lived on.
- **Fixed**: 2026-12-30. These three store a session only when its key is still there (`SET` with `XX`). Test: `TestAnEndedSessionIsNotStoredAgain`.

## BUG-071: a role edit ignored organization_types, and the check for a circle needed absolute_path

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `RoleEdit` and `RoleEditByUid` took `organization_types` only as a `[]string`. An endpoint that lets every field of `new` through
  gives a `[]any`, which was ignored without a message. `RoleEditByUid` ignored the error when the view has no `absolute_path`, and
  then let a role become a child of its own descendant.
- **Fixed**: 2026-12-30. Both kinds of list are saved, and a value that is not a text is answered 400 `INVALID_ORGANIZATION_TYPES`. The check goes up
  through `parent_id`. Tests: `TestPostgresRoleEditSavesOrganizationTypes`, `TestPostgresRoleEditByUidFindsACircleWithoutAPath`,
  `TestPostgresAnEditThatIsNotClearIsRefused`.

## BUG-070: a read at the same time as InvalidateProfiles stored the old rights again

- **Reported**: 2026-12-30, by a reading of module/session.
- **Cause**: `ValkeyStore.rebuildProfile` reads the profile and then stores it. When `InvalidateProfiles` ran between the two, the old profile
  was stored after it and stayed until the next change.
- **Fixed**: 2026-12-30. The session counts its invalidations in the field `pi`. A profile that was read before the last one is not stored, and is
  read again, up to three times. No new Valkey command is needed. Tests:
  `TestARebuildDoesNotUndoAnInvalidation`, `TestARebuildGivesUpWhenEachReadIsInvalidated`.

## BUG-069: the session list of a user stayed in Valkey without an end after Rotate

- **Reported**: 2026-12-30, by a reading of module/session.
- **Cause**: The script of `ValkeyStore.Rotate` removed the old session from the list before it added the new one. A list that loses its only
  member is deleted, and the new list had no lifetime.
- **Fixed**: 2026-12-30. The new session is added first, so the list keeps its lifetime. Test: `TestRotateKeepsTheLifetimeOfTheIndex`.
- **Limit**: a list that has no lifetime from before the fix gets one at the next sign-in of the user.

## BUG-068: a bad public key was a server error, and a missing configuration was a panic

- **Reported**: 2026-12-30, by a reading of module/self.
- **Cause**: `SelfPrelogin` and `SelfPreloginCaptcha` returned the error of a public key that is not hexadecimal or not a key as it was, a
  500. They and `SelfConfiguration` used a configuration without a check that the service has loaded it.
- **Fixed**: 2026-12-30. The key is answered 400 `INVALID_PUBLIC_KEY`. A missing configuration is the error `CONFIGURATION_NOT_LOADED` with its name.
  Tests: `TestPreLoginRefusesAKeyThatIsNotOne`, `TestAMissingConfigurationIsAnError`.

## BUG-067: a session that could not be stored or deleted at a refresh left no message

- **Reported**: 2026-12-30, by a reading of module/self.
- **Cause**: `MiddlewareUserLoggedAndPrivilegeCheck` and `makeSession` of `module/self/self.go` ignored the error of the session store.
- **Fixed**: 2026-12-30. A warning `SESSION_NOT_STORED` or `SESSION_NOT_DELETED` has the user id and the cause, never the session key. Test:
  `TestPrivilegeRefreshLogsAStoreThatDoesNotWrite`.

## BUG-066: a failure of the database or the storage was reported as `not found`

- **Reported**: 2026-12-30, by a reading of module/user_management and module/self.
- **Cause**: `UserCreate` and `UserCreateV2` answered 400 `ORGANIZATION_NOT_FOUND` or `ROLE_NOT_FOUND` for each error of the database. The four
  avatar downloads of `module/self/self.go` answered `SELF_AVATAR_NOT_FOUND` for each error of the storage. The reason was nowhere.
- **Fixed**: 2026-12-30. The user handlers return the error of the database, a 500. The avatar answer is the same, and its error has the cause for
  the log. Tests: `TestPostgresUserCreateSaysWhenTheDatabaseFails`, `TestAvatarDownloadKeepsTheCause`.

## BUG-065: a user without a password got a server error at the password check

- **Reported**: 2026-12-30, by a reading of module/self.
- **Cause**: `UserPasswordVerify` and `TxUserPasswordVerify` return an error for a user without a row in `user_password`, for example one who
  signs in only with OpenID Connect. The five password sign-in handlers and the two password changes answered 500 for it, which also
  told a caller that such a user exists.
- **Fixed**: 2026-12-30. The answer is the one of a wrong password, 401. `user_management.ErrUserPasswordNotFound` is new and has the text of
  before. Test: `TestAUserWithoutAPasswordIsRefusedAsForAWrongOne`.

## BUG-064: a user could get a deleted organization or a deleted role

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `UserCreate`, `UserCreateV2`, `UserCreateBulk`, `UserRoleMembershipCreate`, `RoleCreate` and `RoleEditByUid` used lookups that
  also give deleted rows, or did not look at all.
- **Fixed**: 2026-12-30. A deleted row counts as absent: 400 from the two user handlers, 422 from the bulk create, and 404 for a role that is given
  to a user or set as a parent. The own parent of a role, sent back, passes also when it is deleted. Tests:
  `TestPostgresNoNewUserInADeletedOrganizationOrRole`, `TestPostgresADeletedRoleIsNotGiven`.

## BUG-063: a bulk XLSX file with the id 2.7 gave the role or organization 2

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `bulkUserColumnAsInt64` cut the fraction of a number of an XLSX cell. The bulk create of organizations refused such a number
  already.
- **Fixed**: 2026-12-30. The file is answered 422, with the column and the value in the error. Tests: `TestBulkUserColumnAsInt64`,
  `TestPostgresBulkXLSXRefusesAnIdWithAFraction`.

## BUG-062: an empty column name in a bulk CSV file moved the values to other columns

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: The CSV readers of the bulk create of users and organizations removed the empty names of the header, but not the values below
  them. Each later value got the name of the column after its own. The answer for a file without a header also held a literal `%s` in
  place of the reason.
- **Fixed**: 2026-12-30. A column without a name is left out with its values, and the answer has the reason. Tests:
  `TestPostgresBulkCSVWithAnEmptyHeader`, `TestPostgresBulkCSVWithoutAHeader`.

## BUG-061: a column name in capitals went around the checks of an edit

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `OrganizationEdit`, `OrganizationEditByUidHandler` and `DoUserEdit` looked for `parent_id`, `status` and other names in `new`
  in small letters only. The database reads `PARENT_ID` as the same column. When the endpoint lets every field of `new` through, such
  a name moved an organization outside the scope of the caller or under its own descendant, and changed its status.
- **Fixed**: 2026-12-30. The names that a check needs are read in any letter case and with a table name in front. Two fields for one column are
  answered 400 `FIELD_SENT_TWICE`. Tests: `TestPostgresOrganizationEditChecksANameInCapitals`,
  `TestPostgresOrganizationEditSavesANameWithTheTable`, `TestPostgresUserEditKnowsANameInCapitals`, `TestPostgresAnEditThatIsNotClearIsRefused`.

## BUG-060: a create handler stopped with a panic on a parameter that the endpoint does not declare

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `UserCreate`, `UserCreateV2` and `PrivilegeCreate` read `aepr.ParameterValues[name].Value` without a check, and the entry is nil
  for such a parameter. BUG-027 was the same fault in another place.
- **Fixed**: 2026-12-30. An optional parameter is left out, and a mandatory one is answered 400 with its name. Test:
  `TestPostgresCreateWithoutAParameter`.

## BUG-059: UserUndelete never found the deleted user

- **Reported**: 2026-12-30, by a reading of module/user_management.
- **Cause**: `UserUndelete` of `module/user_management/user_management_user.go` looked the user up with a function that leaves out deleted rows,
  so the answer was always 404 `USER_NOT_FOUND`.
- **Fixed**: 2026-12-30. The lookup finds deleted rows too. Test: `TestPostgresUserUndelete`.
- **Limit**: the roles and organizations of the user come back with the user, unless the service removed them at the delete.

## BUG-058: a privilege version could get a lifetime, and removed rights came back

- **Reported**: 2026-12-30, by a reading of module/self.
- **Cause**: `SessionKeyToSessionObject` of `module/self/self.go` read any key of the session store with `GETEX`. A bearer value
  `privilege_version:<user id>` gave that version the lifetime of a session. When the version ended, it started at 1 again, and an
  old session made at version 1 looked current with rights that were taken away.
- **Fixed**: 2026-12-30. Such a key is answered 401 and is not read. `user_management.IsPrivilegeVersionKey` is new. Test:
  `TestAVersionKeyIsNotASessionKey`.

## BUG-057: a global store that failed switched the maintenance mode off without a message

- **Reported**: 2026-12-30, by a reading of module/self.
- **Cause**: `CheckMaintenanceMode` and `SystemModeIsMaintenance` of `module/self/self.go` took each error of the global store as the normal
  mode. A mode that is not set gives no error, so an error is only a store that does not answer or a value that is not JSON.
  Users came in during maintenance then, and the log said nothing.
- **Fixed**: 2026-12-30. A warning `SYSTEM_MODE_UNKNOWN` is in the log, at most once a minute. The new field
  `DxmSelf.RefuseWhenSystemModeUnknown`, off by default, answers 503 in place of that. Tests:
  `TestMaintenanceModeLogsAStoreThatDoesNotAnswer`, `TestAnUnknownSystemModeRefusesWhenAServiceSaysSo`.
- **Limit**: with the setting off, requests go on as in the normal mode, as before. `SystemModeIsMaintenance` returns only a bool, so it
  stays false when the store fails, also with the setting on.

## BUG-056: a menu item without item_index disappeared without a message

- **Reported**: 2026-12-28, by a reading of module/self.
- **Cause**: `fetchMenuTree` of `module/self/self.go` skipped a row of `menu_item` whose `item_index` is NULL. The items below it
  were lost too, and the log said nothing.
- **Fixed**: 2026-12-30. The row and the rows below it are still left out, because the menu has no place for them. A warning in the log has
  each id and the reason. Test: `TestMenuLeavesOutAnItemWithoutAnIndex`.

## BUG-055: one of two menu items with the same item_index was lost

- **Reported**: 2026-12-28, by a reading of module/self.
- **Cause**: `fetchMenuTree` kept the children of an item in a Go map with `item_index` as the key, so the later one replaced the
  other. The default of `item_index` is 0, so this is normal data.
- **Fixed**: 2026-12-30. Both are in the menu, in the order of their ids. Test: `TestMenuKeepsItemsWithTheSameIndex`.

## BUG-054: the lower levels of the menu had another shape

- **Reported**: 2026-12-28, by a reading of module/self.
- **Cause**: `fetchMenuTree` made a sorted list only of the children of the top items. Below that, `children` stayed a map, which is
  a JSON object with `item_index` as the key.
- **Fixed**: 2026-12-30. `children` is a sorted list at each level. This changes what a client reads, see the README. Test:
  `TestMenuIsASortedListAtEachLevel`.

## BUG-053: the top menu items had another order at each sign-in

- **Reported**: 2026-12-28, by a reading of module/self.
- **Cause**: `fetchMenuTree` collected the top items from a Go map, which has no order, and did not sort them.
- **Fixed**: 2026-12-30. Each level is sorted by `item_index` and then by `id`. Test: `TestMenuHasTheSameOrderAtEachSignIn`.

## BUG-052: a top menu item was shown without the right for it

- **Reported**: 2026-12-28, by a reading of module/self.
- **Cause**: `fetchMenuTree` removed only children. A top item stayed when the user had no right for it and for nothing below it. The
  endpoints were not open by this: they check the privilege themselves.
- **Fixed**: 2026-12-30. One rule holds at each level: an item is shown when the user has its privilege, or when an item below it is shown. An
  empty menu is an empty list and never null. Test: `TestMenuShowsNoItemWithoutARight`.
- **Limit**: a top item without a privilege, which every user saw before, is now shown only for the items below it.

## BUG-051: a circle in the parents of a menu item stopped the service

- **Reported**: 2026-12-28, by a reading of module/self.
- **Cause**: `setParentMenuItemAllowed` of `module/self/self.go` followed `parent_id` without an end. The stack became full, and Go
  ends the process then: no handler can recover from it. The sign-in or the reload of any user with the right for an item
  in or below the circle did this.
- **Fixed**: 2026-12-30. The menu is read from the top items down, so a circle is never reached. Its items and the items below them are left out,
  and a warning in the log has each id and the reason. Test: `TestMenuLeavesOutACircle`.

## BUG-050: a deleted parent of a menu item stopped the sign-in

- **Reported**: 2026-12-28, by a reading of module/self.
- **Cause**: when the parent of an item was deleted or absent, `fetchMenuTree` wrote to a nil map. This panic stopped the sign-in
  and the reload of a session for every user, with the right for the item or not.
- **Fixed**: 2026-12-30. The item and the items below it are left out, and a warning in the log has each id and the reason. Test:
  `TestMenuLeavesOutAnItemWithoutItsParent`.

## BUG-049: a user could change the columns of the own account through the profile edit

- **Reported**: 2026-12-29, by a reading of module/self.
- **Cause**: `SelfProfileEdit` of `module/self/self.go` dropped from `new` only the columns that the library sets itself
  (BUG-017) and wrote the rest. When a service took `new` as a passthrough object, or declared one of these columns, a
  signed-in user could change the own `loginid`, `status`, `must_change_password`, `loginid_sync_to`, `ldap_loginid`,
  `is_organic` and `is_avatar_exist`. An endpoint that declares only other fields was never open to this.
- **Fixed**: 2026-12-30. `SelfProfileEdit` drops these seven columns, in any letter case, saves the rest and logs the names
  dropped as a warning. The edit by an administrator (`UserEdit`, `UserEditByUid`) still writes them. Test:
  `TestSelfProfileEditFieldsAUserCanChange`.
- **Limit**: every other column is written, `identity_number`, `identity_type`, `address_on_identity_card` and the columns
  of the service included. An endpoint must declare only what a user may change.

## BUG-048: a pre-key opened more than one message

- **Reported**: 2026-12-29, by a reading of module/user_management.
- **Cause**: `PreKeyUnpack` and `PreKeyUnpackCaptcha` of `module/user_management/user_management_user.go` read the pre-key
  with `Get`, and nothing deleted it. A copy of an encrypted message was accepted again until the message was five minutes
  old or the pre-key ended. With one solved captcha a client could send new messages until the pre-key ended.
  `SelfConfiguration`, `SelfPasswordChange` and `UserCreate` were open to this, and the sign-in handlers of a service
  whose `api.OnE2EEPrekeyUnPack` calls one of the two functions. In `UserCreate` the login id is not in the encrypted
  message, so a copied password with another login id made a second user with the same password.
- **Fixed**: 2026-12-30. After the message is opened and checked, `preKeyClaim` deletes the pre-key and goes on only when
  its own delete removed it, so of two requests at the same time one is accepted. A delete that fails refuses the message.
  `UserCreate` returns the error as it is: 404 `PREKEY_NOT_FOUND`, or 500 for the delete that fails. The others answer 422.
  Tests: `TestPreKeyOpensOneMessageOnly`, `TestPreKeyOpensOneOfTwoMessagesAtTheSameTime`,
  `TestPreKeyStaysAfterAMessageOfAnotherSigner`, `TestPreKeyThatCannotBeDeletedOpensNoMessage`,
  `TestSelfConfigurationRefusesACopiedMessage`, `TestSignInRefusesACopiedMessage`,
  `TestUserCreateRefusesACopiedPassword`, `TestUserCreateNeedsANewPreKeyAfterARefusal` and
  `TestUserCreateRefusesWhenThePreKeyCannotBeDeleted`.
- **Limit**: a service whose `api.OnE2EEPrekeyUnPack` reads the pre-key store itself must delete the pre-key itself, as the
  README says.

## BUG-047: a deleted role still gave its privileges

- **Reported**: 2026-12-28, by a reading of module/user_management.
- **Cause**: the soft delete of a role marks only the row of the role. `module/self/self.go` `RegenerateSessionObject`
  read the memberships and the `role_privilege` rows, which stay, and never the role. So the six sign-in handlers and the
  reload of a live session gave the privileges of a deleted role.
- **Fixed**: 2026-12-29. `RegenerateSessionObject` reads each role after the privilege version and skips one that is
  deleted or has no row, also in `user_role_memberships`. When the role cannot be read, there is no session.
  `permission_table.ReadGrants` leaves out a deleted role too. Tests: `TestSignInGivesNoPrivilegeOfADeletedRole`,
  `TestPrivilegeRefreshRefusesThePrivilegeOfADeletedRole`, `TestADeletedRoleTakesOnlyItsOwnPrivileges`,
  `TestPermissionTableLeavesOutADeletedRole` and `TestSignInAnswersAServerErrorWhenTheSessionCannotBeMade`.
- **Limit**: the delete of a role does not raise the privilege version, so a live session keeps the right until its next
  reload. A service ends that with `RaisePrivilegeVersionForRole`, as the README says.

## BUG-046: the fragments listed organizations and roles that were taken away

- **Reported**: 2026-12-28, by a reading of module/user_management.
- **Cause**: `OrganizationIdsFragment`, `RoleNamesTextFragment` and `RoleNameidsTextFragment` of `module/user_management`
  did not look at `is_deleted`, neither of the membership nor of the organization or the role. `v_user` and
  `v_organization` of the unreleased PostgreSQL schema looked at the link only.
- **Fixed**: 2026-12-29. The fragments and the views skip both. Tests: `TestFragmentsLeaveOutWhatWasTakenAway` and
  `TestViewsLeaveOutWhatWasTakenAway` on PostgreSQL, `TestMariaDBFragmentsLeaveOutWhatWasTakenAway` on MariaDB, and
  `TestFragmentsCheckBothMarks`.
- **Limit**: the texts for SQL Server and Oracle were compared as text only, not run on a database.

## BUG-045: a missing session configuration was reported as an expired session

- **Reported**: 2026-12-27, by a reading of module/self.
- **Cause**: `module/self/self.go` `SessionKeyToSessionObject` returned a plain error when `system.sessions` or its
  `session_ttl_in_seconds` was missing or not a whole number, and `MiddlewareUserLoggedAndPrivilegeCheck` answers a
  plain error with 401 `SESSION_EXPIRED`. Without a loaded `system` configuration it panicked.
- **Fixed**: 2026-12-27. The answer is 500 `SESSION_CONFIGURATION_INVALID`, also from the sign-in handlers and the
  language update. The log names the setting. Test: `TestSessionReadTellsAConfigurationFaultFromAnEndedSession`.

## BUG-044: a user suspended during a sign-in got a session that looked current

- **Reported**: 2026-12-27, by a reading of module/self.
- **Cause**: the six sign-in handlers of `module/self/self.go` read the user and the organization before the privilege
  version. When one of them was suspended or deleted between the two reads, the session held the old row at the new
  version, so `MiddlewareUserLoggedAndPrivilegeCheck` took it as current.
- **Fixed**: 2026-12-27. `makeSession` reads the version first, then the user and the organization again, then the
  rights. A suspended or deleted user and a deleted organization get no session. A change after the version is read
  leaves the session at the version before it, and the next request reloads it. What `OnAuthenticateUser` returned stays
  in the session, with the organization's status of now. Tests: `TestSignInDuringASuspensionMakesNoCurrentSession` and
  `TestSignInKeepsTheFieldsOfOnAuthenticateUser`.
- **Limit**: `RegenerateSessionObject` itself does not read the rows again. A service that calls it must read the version
  before the rows, as its comment says.

## BUG-043: an error of the session store put the session key in the log and in the answer

- **Reported**: 2026-12-27, by a reading of module/self.
- **Cause**: the session store names the key in its errors, and the key of a session is the user's credential.
  `module/self/self.go` returned the errors of `SessionRedis.Set`, `GetEx` and `Delete` as they were from the sign-in
  handlers, `SelfLogout`, the language update and, for a value that cannot be decoded, `SessionKeyToSessionObject`. The
  route handler writes a returned error to the log and into the 500 answer.
- **Fixed**: 2026-12-27. The key is taken out of each of these errors. A session that cannot be stored is answered 503
  `SESSION_CREATE_FAILED` (`SESSION_REFRESH_FAILED` from `SelfLoginToken` and the language update), and a sign-out that
  cannot delete the session 503 `SESSION_DELETE_FAILED`. Tests: `TestSessionStoreErrorsDoNotHoldTheSessionKey`,
  `TestLanguageUpdateKeepsTheSessionKeyOutOfItsErrors` and `TestSignInAnswersAServerErrorWhenTheSessionCannotBeMade`.

## BUG-042: a sign-in without a session object was answered 200

- **Reported**: 2026-12-27, by a reading of module/self.
- **Cause**: when the service's `OnCreateSessionObject` returned no session and no error, the six sign-in handlers of
  `module/self/self.go` stored null as the session and answered 200 with a key that did not work. `SelfLoginToken`
  replaced the user's good session with it, which signed the user out.
- **Fixed**: 2026-12-27. `RegenerateSessionObject` returns an error then. Nothing is stored, and the answer is 503
  `SESSION_CREATE_FAILED`, or 503 `SESSION_REFRESH_FAILED` from `SelfLoginToken`, whose user keeps the session. Test:
  `TestSignInAnswersAServerErrorWhenTheSessionCannotBeMade`.

## BUG-041: access taken away while the session store did not answer stayed in use

- **Reported**: 2026-12-27, by a reading of module/user_management.
- **Cause**: `module/user_management/user_management_privilege_version.go` `IncrementUserPrivilegeVersion` only logged a
  warning when the session store did not answer. The suspension, the deletion or the removed role was saved, the version
  did not move, and a live session kept the old access until its next reload or its end. A client that went away just
  after the change was saved had the same effect, because the raise used the context of the request.
- **Fixed**: 2026-12-27. `UserSuspend`, `UserDelete`, `UserEdit`, the two deletions of a role membership,
  `OrganizationEdit` and `OrganizationDelete` raise the version before the change is saved. When that fails, nothing is
  saved and the answer is 503 `ACCESS_CHANGE_NOT_SAVED`. They raise it again after the change is saved, because a session
  reloaded between the two holds the old access. When only that one fails, the answer is 503
  `ACCESS_CHANGE_SAVED_SESSIONS_NOT_ENDED`. Neither raise stops when the client goes away. `RaiseUserPrivilegeVersion`,
  `RaisePrivilegeVersionForRole` and `RaisePrivilegeVersionForOrganization` are new and return the error. The
  `Increment...` functions still only log, for changes that take nothing away. Tests: the `TestAccessRemoval...` tests.
- **Limit**: when the store stops answering between the two raises and a session of the user is reloaded in the same
  moment, that session keeps the old access until the version is raised again. The answer says so and how to raise it.
  `OrganizationEdit` and `OrganizationDelete` have written their answer by then, so for them it is in the log only.

## BUG-040: a right taken away during a sign-in stayed in use

- **Reported**: 2026-12-27, by a reading of module/self.
- **Cause**: `module/self/self.go` `RegenerateSessionObject` read the rights first and the privilege version last. When a
  right was taken away between the two reads, the new session held the old rights at the new version, so it looked
  current to `MiddlewareUserLoggedAndPrivilegeCheck` and the removed right stayed in use until the next change of
  rights or the end of the session.
- **Fixed**: 2026-12-27. The version is read first. A change of rights during the reads then leaves the session at the
  version before it, and the next request refreshes the session. Test:
  `TestSignInDuringAChangeOfRightsDoesNotKeepTheRemovedRight`.
- **Limit**: this fix covered the rights only, not the user and organization rows, which a sign-in read before the
  version; BUG-044 did.

## BUG-039: a server fault at sign-in was answered 401 with the text of the error

- **Reported**: 2026-12-27, by a reading of module/self.
- **Cause**: the six sign-in handlers of `module/self/self.go` (`SelfLogin`, `SelfLoginV2`, `SelfLoginCaptcha`,
  `SelfLoginCaptchaV2`, `SelfLoginCaptchaV3`, `SelfLoginToken`) answered every error of `RegenerateSessionObject` with
  401 `SESSION_KEY_EXPIRED` and put the error's text in the body. After a database error the client saw the query, with
  its schema and table names. A client of `SelfLoginToken` that signs out on 401 did so.
- **Fixed**: 2026-12-27. The first five answer 503 `SESSION_CREATE_FAILED` and store no session. `SelfLoginToken`, whose
  user has a session already, answers 503 `SESSION_REFRESH_FAILED` and keeps it. The answer says what the client can do;
  the full error is in the log, under the answer's `error_log_ref`. `RegenerateSessionObject` returns the cause of a
  failed version read instead of `PRIVILEGE_VERSION_READ_FAILED`, so that the cause is in the same log entry. Test:
  `TestSignInAnswersAServerErrorWhenTheSessionCannotBeMade`.

## BUG-038: a session store that did not answer was reported as an expired session

- **Reported**: 2026-12-27, by a reading of module/self.
- **Cause**: `module/self/self.go` `MiddlewareUserLoggedAndPrivilegeCheck` answered every error of
  `SessionKeyToSessionObject` with 401 `SESSION_EXPIRED`, the failed read of the session store included. A client that
  signs out on 401 did so in an outage of the store.
- **Fixed**: 2026-12-27. When the store does not answer, `SessionKeyToSessionObject` returns an error that holds an
  `api.DXAPIError`, and the middleware answers 503 `SESSION_REFRESH_FAILED`. The stored session is not changed. The full
  error is in the log without the session key. An absent session is answered 401 as before, and so is a stored value
  that is not a JSON object, because no later request can read it either. Tests:
  `TestSessionReadTellsAStoreFaultFromAnEndedSession` and `TestPrivilegeRefreshRefusesWhileTheReloadFails`.

## BUG-037: a privilege version that could not be read counted as version 1, so a removed right stayed in use

- **Reported**: 2026-12-27, by a reading of module/user_management.
- **Cause**: `module/user_management/user_management_privilege_version.go` `GetOrInitUserPrivilegeVersion` treated every
  read error as a missing key, and answered 1 when the second read failed too. A session made at version 1 then looked
  current to `module/self/self.go` `MiddlewareUserLoggedAndPrivilegeCheck`, so a right that was taken away stayed in use
  while the session store did not answer that read.
- **Fixed**: 2026-12-27. The new `ReadOrInitUserPrivilegeVersion` initializes the version only when the key is missing
  and returns every other error. The middleware refuses the request with 503 `SESSION_REFRESH_FAILED` and keeps the
  stored session. `RegenerateSessionObject` returns an error, so no session is made at an unknown version, at sign-in
  included. `GetOrInitUserPrivilegeVersion` keeps its signature for other callers, is deprecated, and answers -1 when
  the version cannot be read. Tests: `TestReadOrInitUserPrivilegeVersion`,
  `TestRegenerateSessionObjectRefusesAnUnreadableVersion` and `TestPrivilegeRefreshRefusesWhileTheReloadFails`.
- **Limit**: this fix did not change the read of the session itself, which comes first from the same store; BUG-038 did.

## BUG-036: a database error during a privilege refresh signed the user out

- **Reported**: 2026-12-27, by a reading of module/self.
- **Cause**: `module/self/self.go` `MiddlewareUserLoggedAndPrivilegeCheck` treated an error of `User.GetById` or
  `Organization.GetById` as a row that does not exist: it answered 401 `SESSION_EXPIRED` or 403
  `ORGANIZATION_NOT_FOUND` and deleted the stored session. After a database outage, each user whose rights had changed
  and who had sent a request meanwhile had to sign in again.
- **Fixed**: 2026-12-27. An error refuses the request with 503 `SESSION_REFRESH_FAILED` and keeps the stored session, so
  the first request after the fault works. Only a row that is really absent ends the session, with the same answers as
  before. Tests: `TestPrivilegeRefreshRefusesWhileTheReloadFails` and
  `TestPrivilegeRefreshEndsTheSessionOfAnAbsentRow`.

## BUG-035: a failed privilege refresh kept the old session and the old rights

- **Reported**: 2026-12-25, by a reading of module/self.
- **Cause**: `module/self/self.go` `MiddlewareUserLoggedAndPrivilegeCheck` only logged a warning when
  `RegenerateSessionObject`, or the service's `OnCreateSessionObject` that it calls, returned an error, and nothing
  when the hook returned no session and no error. The request then went on with the old session, so a right that was
  taken away stayed in use while the failure lasted.
- **Fixed**: 2026-12-27. Such a request is refused with 503 `SESSION_REFRESH_FAILED`. The answer says that the reload
  failed and what the caller can do; the full error is in the log, under the answer's `error_log_ref`. The stored
  session stays at its old version, so the first request after the fault reloads it and the user stays signed in.
  While such a fault lasts, every request of a user whose rights changed is refused; other users are not affected.
  Test: `TestPrivilegeRefreshRefusesWhileTheReloadFails`.
- **Limit**: this fix did not change the reads of the user and organization rows, which come first; BUG-036 did.

## BUG-034: a refused request stored a refreshed session without the service's own fields

- **Reported**: 2026-12-25, by a reading of module/self.
- **Cause**: `module/self/self.go` `MiddlewareUserLoggedAndPrivilegeCheck` ignored the `allowed` result of
  `RegenerateSessionObject`. When the new rights did not allow the endpoint, that function returned before it called
  `OnCreateSessionObject`, and the middleware stored the incomplete object under the current privilege version. The
  request was refused, but the next ones used a session without the fields the service adds, until the next refresh
  or sign-in.
- **Fixed**: 2026-12-25. The middleware stores the refreshed session only when the request is allowed. A refused
  request is still checked against the new rights; the stored session keeps its old version, so the next request
  refreshes it again. Test: `TestPrivilegeRefreshKeepsTheServiceFieldsAfterARefusal`.

## BUG-033: a removed right stayed in use for a user without a language

- **Reported**: 2026-12-25, by a reading of module/self.
- **Cause**: `module/self/self.go` `RegenerateSessionObject` kept the error of reading the user's `language`. When the
  new rights did not allow the endpoint, it returned `allowed` false with that error, so
  `MiddlewareUserLoggedAndPrivilegeCheck` took the refresh as failed, logged a warning and checked the old session
  with the old rights. For a user row without a language (NULL, or no such column), the endpoint of the removed right
  stayed open until a request to an endpoint the user may still call refreshed the session, or the session ended.
- **Fixed**: 2026-12-25. A missing language is no error: the default `id` is used, and a refusal comes back without
  an error. The sign-in handlers call the same function, so a sign-in endpoint that has `Privileges` now answers such
  a user 403 `USER_ROLE_PRIVILEGE_FORBIDDEN`, not 401 `SESSION_KEY_EXPIRED`. Test:
  `TestPrivilegeRefreshRefusesARemovedPrivilege`.

## BUG-003: TestValkeyRefusedCredentialReconnectsOnce failed now and then with "redis: client is closed"

- **Reported**: 2026-11-16, while adding the OpenBao provider. Seen in 2 of 5 runs of the whole credentials
  package after the OpenBao and PostgreSQL tests: `redis_connection_test.go:131: call after the rotation: ping on
  Valkey x at 127.0.0.1:26379/0: redis: client is closed`.
- **Cause**: the test's own `CloseGrace` of 10 ms, not the library. After `CLIENT KILL`, eight calls take the old
  client; the first one refused with `WRONGPASS` reconnects, and the old client is closed `CloseGrace` later. A
  call that took the old client and is still running then gets `redis: client is closed`, which is not an
  authentication error, so `RedisConnection.do` does not move it to the new client. A timeline of the order (kill,
  reconnect, close, each call's first try with its duration) showed two such calls: one still waiting for or
  dialing a connection (it failed after 7.3 ms, below go-redis's shortest retry back-off of 8 ms), and one in
  go-redis's retry back-off after the killed connection's EOF (it failed after 25 ms). On the Mac, where Valkey runs
  in a Podman machine and the dials of the old client's calls follow one another, a call on the old client ended
  about 6 ms before the close at 10 ms; the extra load of the OpenBao and PostgreSQL containers used up that margin.
  On the Linux runner the dials are faster and it never failed (0 of 80 runs, with and without `-race`); on the Mac
  0 of 30 runs at 10 ms. With the grace cut to 1 ms it failed 10 of 10 runs, with and without `-race`, with the
  reported text.
- **Why not the library**: with go-redis v8.11.5's defaults (3 retries, back-off of 8 ms doubling, capped at
  512 ms) a call's back-offs add up to at most about 136 ms, plus its dials; the default `CloseGrace` of 30 s is far
  above that. Only a single call that runs longer than `CloseGrace` (such as a long blocking command) is closed
  under it, which is how `CloseGrace` is documented to work.
- **Fixed**: 2026-12-06. The test's grace is 1 s, with the reason beside it. The whole credentials package passes
  50 runs in a row on the Mac, with and without `-race`. `tools/test-credentials.sh` and an OpenBao test no longer
  name BUG-003 as an open reason.

## BUG-014: the endpoint rate limit keyed on a client-sent X-Forwarded-For, so a client could step around it

- **Reported**: 2026-12-03, by the line-by-line audit of module/self.
- **Cause**: `module/self/self.go` `MiddlewareRequestRateLimitCheck` used the whole `X-Forwarded-For` header as the
  rate-limit key whenever the request had one, and `aepr.Request.RemoteAddr` only otherwise. The header comes from
  the client (on E2EE endpoints from the decrypted payload's header), so a client that sent a new value on every
  request got a new bucket every time and the limit of each rate-limited endpoint (login, pre-login, captcha)
  never applied: password guessing was not slowed by it. Behind a proxy that appends to the header, the key was the
  whole list, which the client's own first entry still changed. Without the header the key was `RemoteAddr` with
  its port, so a new TCP connection also got a new bucket.
- **Fixed**: 2026-12-06. The key is chosen by one function, `rateLimitClientKey` (`module/self/rate_limit_key.go`):
  the TCP peer's address without its port. `X-Forwarded-For` is read from the transport header only (never from the
  payload's header), and only when the TCP peer is in the new setting `system.rate_limit.trusted_proxies` (IP
  addresses and CIDR ranges; empty by default); the key is then the right-most address of the header that is not a
  trusted proxy. When the header is present but not used (empty list, untrusted peer, every entry trusted, an entry
  that is not an address), a warning naming the setting and what to do is logged, at most once per peer address
  and hour. An invalid entry in the setting refuses the request with 500 `RATE_LIMIT_TRUSTED_PROXIES_INVALID`
  naming the entry. A deployment behind a reverse proxy must set the list, or all its users share one bucket.
  Tests: `TestRateLimitIgnoresForwardedForFromAnUntrustedPeer` and
  `TestRateLimitBehindATrustedProxyIgnoresAForgedFirstEntry` (Valkey, `tools/test-valkey.sh`), which failed before
  the fix (request 4 of a limit of 3 passed); `TestRateLimitClientKey` (the table), `TestParseRateLimitTrustedProxies`,
  `TestRateLimitTrustedProxiesFromConfiguration`, `TestRateLimitInvalidTrustedProxiesRefusesTheRequest`,
  `TestRateLimitWarningThrottle`, `TestRateLimitWarningCutsAndQuotesTheHeader`.

## BUG-032: the reset tool's HOW_TO_USE template told projects to deploy it and gave wrong defaults

- **Reported**: 2026-12-04, by the line-by-line audit of tools/reset-databases (review round 2).
- **Cause**: `templates/HOW_TO_USE.template.md`, from which a project generates its tool's guide, showed a
  Containerfile, a `podman run` and a Kubernetes Job that runs the tool, against the package's rule that the tool
  is never deployed. Its variable table gave `true` and `1` as the development defaults of
  `<PREFIX>_RESET_DELETE_AND_CREATE_DB` and `<PREFIX>_RESET_BYPASS_CONFIRMATION`, where the code (`reset.go`,
  `run_no_vault.go`) defaults both to false. Its "fresh setup" command, and the same command in
  `templates/README.template.md`, left out `<PREFIX>_RESET_DELETE_AND_CREATE_DB=true`, so it did not drop the
  databases it said it dropped, and its "Generate DDL Files Only" task ran a whole reset.
- **Fixed**: 2026-12-04. The container and Kubernetes sections are replaced by the never-deployed rule, the defaults
  match the code, the fresh-setup commands set `<PREFIX>_RESET_DELETE_AND_CREATE_DB=true`, and the DDL-only task
  says it is not supported. Documentation only; no test.

## BUG-031: the built-in field filter let IS_DELETED, UID and other upper- or mixed-case names through

- **Reported**: 2026-12-04, by the review of BUG-028.
- **Cause**: `user_management.IsBuiltInRowField`, which `DropBuiltInRowFields` and so the user, organization,
  profile (BUG-017) and webapp (BUG-028) edits use, compared the exact lower-case names. dxlib accepts any
  `[a-zA-Z_][a-zA-Z0-9_]*` key in `new` and writes it unquoted on PostgreSQL, which folds it to lower case;
  MariaDB and SQL Server ignore the case of column names. So `new = {"IS_DELETED": true, "UID": "x",
  "Created_At": ...}` passed the filter and soft-deleted, re-keyed or re-dated the row.
- **Fixed**: 2026-12-04. The names are compared in lower case. The filter moves to a new leaf package,
  `module/rowfields` (`IsBuiltIn`, `Drop`), which imports only the standard library; `user_management` keeps
  `IsBuiltInRowField` and `DropBuiltInRowFields` as wrappers, and `module/webapp` imports `rowfields`, so it no
  longer links `user_management`'s dependencies (`go list -deps ./module/webapp`: 963 packages before, 599 after).
  Tests: `user_management` `TestDropBuiltInRowFields` and `webapp` `TestEditIgnoresBuiltInFields` (PostgreSQL),
  both with upper- and mixed-case keys, which failed before the fix (the UPDATE set `UID`, `IS_DELETED` and
  `Created_At`); `rowfields` `TestIsBuiltInIgnoresCase` and `TestDrop`.

## BUG-030: the picture of a soft-deleted announcement could still be read and replaced

- **Reported**: 2026-12-03, by the IDOR check of module/general; the owner chose on 2026-12-04 that a deleted
  announcement's picture answers 404.
- **Cause**: the announcement picture handlers looked the announcement up with dxlib's `ShouldGetById` and
  `ShouldGetByUid`, which do not filter `is_deleted`, while the announcement list and read skip deleted rows. A
  caller with a deleted announcement's id or uid could download its picture or overwrite it. An absent
  announcement was answered with dxlib's `ROW_SHOULD_EXIST_BUT_NOT_FOUND` error, not 404.
- **Fixed**: 2026-12-04. The seven lookups go through `announcementById` and `announcementByUid`
  (`GetByIdNotDeleted`, `GetByUidNotDeleted`), which answer a deleted or absent announcement 404
  `RECORD_NOT_FOUND`. Test: `TestAnnouncementPictureOfADeletedAnnouncementIsNotFound` (PostgreSQL, all eleven
  handlers; before the fix the deleted row got past the lookup and the absent one was not a 404).

## BUG-029: on MariaDB a RESET_PER_MONTH form number counter never started again in a new month

- **Reported**: 2026-12-03, by the line-by-line audit of module/form_number_management.
- **Cause**: the MariaDB query of `Generate` assigned `last_year` and `last_month` before `last_sequence` in its
  `ON DUPLICATE KEY UPDATE` list. MariaDB evaluates those assignments left to right and each expression sees the
  columns assigned before it, so the `CASE` compared the new month with itself, always found it equal, and the
  counter went on from the last month's sequence (`M-2612-0042` where `M-2612-0001` was due). PostgreSQL, SQL
  Server and Oracle evaluate every assignment against the stored row and are not affected.
- **Fixed**: 2026-12-03. `last_sequence` is assigned first. Test: `TestMariaDBResetPerMonthStartsAgainInANewMonth`
  against MariaDB 11.4.5 through the new `tools/test-mariadb.sh` (failed with `M-2612-0042` before the fix), with
  `TestMariaDBContinuousKeepsCounting`.

## BUG-028: webapp app and page edits wrote is_deleted, uid and the audit columns a request sent

- **Reported**: 2026-12-03, by the built-in security field check of module/webapp.
- **Cause**: `DxmWebapp.AppEdit` and `DxmWebapp.PageEdit` called dxlib's `DXTable.RequestEdit`, which writes every
  key of `new` into the row. An endpoint that declares `new` as a passthrough object, or a client that sends the
  whole row back, set `uid`, `is_deleted`, `created_at`, `created_by_*` and `last_modified_by_*` as sent: a row could
  be soft-deleted, re-keyed or re-attributed through an edit. The same shape as BUG-017 in the user, organization
  and profile edits.
- **Fixed**: 2026-12-03. Both edits drop those fields (`user_management.DropBuiltInRowFields`, since BUG-031
  `rowfields.Drop`, in any letter case) before the write and
  log the names dropped as a warning. Test: `TestEditIgnoresBuiltInFields` (PostgreSQL, `tools/test-postgres.sh`,
  which now runs `module/webapp`; before the fix the UPDATE set `uid`, `is_deleted` and the `created_*` and
  `last_modified_by_*` columns from the request).

## BUG-027: webapp and external_system create handlers panicked on a parameter left out

- **Reported**: 2026-12-03, by the line-by-line audit of module/webapp and module/external_system.
- **Cause**: `DxmWebapp.AppCreate`, `DxmWebapp.PageCreate` and `DxmExternalSystem.ExternalSystemCreate` read their
  parameters as `aepr.ParameterValues[k].Value.(T)`. An endpoint that does not declare one of them, or declares it
  optional and gets a request without it, has no entry there, so the handler dereferenced nil; dxlib recovers the
  panic and answers 500 with a stack in the log, naming no parameter. A value of another type panicked the same way
  (`external_system` checked only `configuration`).
- **Fixed**: 2026-12-03. Each parameter is read through dxlib's typed getters; one left out is answered 400
  `REQUEST_FIELD_VALUE_IS_NOT_EXIST:<name>`, one of the wrong type 400 naming it. Tests:
  `module/webapp` and `module/external_system` `TestCreateWithoutParametersIsABadRequest` (both panicked before
  the fix).
- **Fixed further**: 2026-12-04, from the review. The webapp edit helper added for BUG-028 read `new` and the row
  id the same unchecked way: an edit without `new` reached `DXTable.DoUpdate` as a nil map, which panicked when
  dxlib wrote the audit fields into it. Both are now required and answered 400 `REQUEST_FIELD_VALUE_IS_NOT_EXIST:
  <name>` when missing or null. Test: `TestEditWithoutNewIsABadRequest` (failed before).

## BUG-026: an image update that failed after its checks had already overwritten the stored source

- **Reported**: 2026-12-03, by the line-by-line audit of lib.
- **Cause**: `ImageObjectStorage.Update` uploaded the source to its object storage right after the dimension check
  (`image.DecodeConfig`, which reads the header only) and decoded, scaled and encoded the processed images after.
  A body with a valid header and cut or corrupt pixel data, a processed image whose object storage is not
  configured, or a scale that could not be encoded was refused (422 or 404) with the source already replaced and
  the processed images still the old ones. A very wide image scaled to a narrow width rounded to 0 rows (400x1 at
  width 10), so every such upload failed with `RESIZED_IMAGE_WEBP_ENCODE_FAILED:(10x0)` after the write.
- **Fixed**: 2026-12-03. The image is decoded and every processed image is scaled and encoded before anything is
  written; then the source is uploaded, then each processed image. A processed image is at least one row high, and
  a configured width of 0 or less is refused (500 `PROCESSED_IMAGE_WIDTH_NOT_POSITIVE`) before the write. A storage
  failure during the uploads can still leave a new source with some old processed images; the error names the
  storage. Tests: `TestImageUpdateCorruptBodyStoresNothing`, `TestImageUpdateUnknownProcessedStorageStoresNothing`,
  `TestImageUpdateWideImageKeepsOnePixelHeight` (all failed before the fix), `TestImageUpdateValidImageStoresSourceThenVariants`.

## BUG-025: while one error was written to error_log, every other goroutine's errors skipped all log handlers

- **Reported**: 2026-12-03, by the line-by-line audit of module/audit_log.
- **Cause**: `DxmAudit.DoError` kept itself from re-entering (its insert logs through dxlib's log, which calls
  `log.OnError` again) by setting dxlib's global `log.OnError` to nil for the length of its insert and restoring it
  after. Every other goroutine reads `log.OnError` in `LogText` without a lock, so this was a data race, and
  meanwhile their warnings and errors reached no handler at all: no error_log row, no Telegram message, no log
  file. In the test, 8 goroutines logging 25 errors each reached the handler chain 9 to 25 times out of 200.
- **Fixed**: 2026-12-03. `log.OnError` is never written. A call of `DoError` made from inside `DoError` on the same
  goroutine (the insert's own logging, and the insert failure it logs) returns at once; the goroutines inside it
  are kept in a `sync.Map` by goroutine id. The insert failure now reaches the other handlers of the chain
  (Telegram, log file); before, it reached only the console. Test: `TestDoErrorLeavesTheGlobalHandlerAlone`
  (`go test -race`: data race on `log.OnError` and 9 to 25 of 200 errors handled before the fix).
- **Fixed further**: 2026-12-04, in review. The first fix ran every insert under one process-wide mutex, and that
  mutex was still held while the insert's own reconnect warnings and the insert failure ran the handler chain:
  with error_log unreachable and `log.SetTelegramBot` set, every goroutine that logged a warning waited behind
  another goroutine's Telegram posts (`http.DefaultClient`, no timeout). Now only the first lookup and connection
  of the error_log database is guarded (dxlib does it without a lock of its own; `Connect` logs at Info level
  only, which no Telegram handler sends), and the insert and its failure run with no lock held. A goroutine that
  finds another one connecting does not wait: its error is not stored in error_log and `DoError` returns
  `AUDIT_LOG_ERROR_LOG_CONNECTING` (the error still reaches the other handlers). Once connected, a lost
  connection is re-established by dxlib's `Insert` itself, without a lock: dxlib's reconnect race, reported
  separately. Test: `TestDoErrorDoesNotWaitOnAnotherGoroutinesHandlers` (the second `DoError` waited 5 s on the
  first goroutine's blocked handler before this change).

## BUG-024: the reset tool without Config.Framework panicked on a missing or malformed setting

- **Reported**: 2026-12-03, by the line-by-line audit of tools/reset-databases.
- **Cause**: the settings phase of `Run` and `RunNoVault` (`defineConfiguration`, `defineConfigurationNoVault`)
  read `configuration.Manager.Configurations["storage"].Data` with no check, took the first database's storage
  entry and its `database_type` by type assertion, and (in `Run`) the `redis` configuration and each of its
  entries the same way. A project whose `OnDefineConfiguration` did not define `storage`, named a database that
  has no storage entry, gave a `database_type` that is not a string, or set `DisableRedisConnections` with no
  `redis` configuration, got a Go panic ("invalid memory address", "interface conversion") that named no setting.
  The framework (`Config.Framework`) does not take this path.
- **Fixed**: 2026-12-03. Each is an error naming the configuration, the entry and what was found; with no `redis`
  configuration, `DisableRedisConnections` has nothing to turn off. Test: `TestDefineConfigurationNamesAMissingSetting`
  (eight cases, `Run` and `RunNoVault`; all panicked before the fix).

## BUG-023: an error message over 16000 bytes, or one carrying a NUL byte, could fail its error_log insert

- **Reported**: 2026-12-03, by the line-by-line audit of module/audit_log.
- **Cause**: `DxmAudit.DoError` cut a message of 16000 bytes or more at byte 16000, which can split a multi-byte
  UTF-8 character, and then added `...`, so the stored message was 16003 bytes, past the 16000 the table declares.
  It also put the cause's `Error()` text in front of the message as it was: dxlib's `LogText` writes NUL and other
  control bytes out in the text it hands on, but not in that prefix, and neither touches invalid UTF-8. PostgreSQL
  refuses a text value with a NUL byte or invalid UTF-8, so the error_log row was lost and only the insert
  failure reached the console.
- **Fixed**: 2026-12-03. The message (cause included), the stack, the location and the URL go through
  `log.SanitizeForPostgreSQL` and `strings.ToValidUTF8`; the message is cut on a character boundary so that it
  is 16000 bytes at most with its `...`. Test: `TestErrorLogMessageIsStorableText` (a character at the cut, a NUL
  in the cause, invalid UTF-8, 16003 bytes: all failed before the fix).

## BUG-022: a migration holding END (PostgreSQL's COMMIT) passed the loader's transaction check

- **Reported**: 2026-12-03, by the line-by-line audit of tools/reset-databases.
- **Cause**: `migrate.transactionControl` refused a migration with `COMMIT`, `ROLLBACK`, `ABORT`, `BEGIN`,
  `START TRANSACTION` or `PREPARE TRANSACTION`, but not `END [WORK | TRANSACTION]`, which PostgreSQL runs as
  `COMMIT`. A migration with `END;` was loaded, and when run it committed the reset's transaction at that point,
  so a failure after it no longer rolled back what came before.
- **Fixed**: 2026-12-03. A statement starting with `END` is refused like `COMMIT`. To keep the `END` that closes a
  `CASE` expression or a SQL-standard routine body (`BEGIN ATOMIC ... END`) from being taken for it, statements
  are split as psql splits them: a semicolon inside such a body does not end the statement. Test:
  `TestTransactionControlReadsPastQuotes` (`SELECT 1; END;`, `END TRANSACTION;`, `end work`, and an extra `END`
  after a `BEGIN ATOMIC` body were all passed before the fix).
- **Fixed further**: 2026-12-04, from the review. A reserved word used as a column name after `AS` or a dot
  (`SELECT 1 AS case; COMMIT;`, `SELECT t.case FROM t; COMMIT;`) opened a CASE that never closed, so every later
  statement went unchecked. Such a word now opens and closes nothing, and a `CASE` or `BEGIN ATOMIC` still open at
  the end of the file is refused by name, since the statements after it could not be checked. Tests:
  `TestTransactionControlReadsPastQuotes` (the `AS case`, `t.case` and never-closed cases failed before),
  `TestLoadRefusesAnUnclosedBody`, and `TestLoadExampleMigrations` (the example tool's migrations load).

## BUG-021: the lockout status of a locked account reported 0 failed attempts

- **Reported**: 2026-12-03, by the line-by-line audit of module/account_lockout.
- **Cause**: `GetLockoutStatus` filled `failed_attempts` from the failed-attempt counter. `lockAccount` resets
  that counter right after it sets the lock (so a wrong password after the lock ends does not re-lock at once), so
  a locked account showed 0, or only the attempts made since. The count that locked it is kept in the lock's own
  `failed_count` field, which nothing read.
- **Fixed**: 2026-12-03. `failed_attempts` is read from the lock's `failed_count`. `lockout_reason` is unchanged.
  Test: `TestLockoutStatusOfALockedAccountKeepsItsFailedAttempts` (Valkey; reported 0 for 5 before the fix);
  `tools/test-valkey.sh` runs `./module/account_lockout/` from now on.

## BUG-004: passkey DBStore.Add can store more passkeys than maxPerUser under concurrent adds

- **Reported**: 2026-12-03, found while writing the device registry's limit check (`module/device`). Present since
  the passkey module came in (985b23a, 2026-11-15; v2.0.0 and later).
- **Cause**: `module/passkey/store_db.go` `Add` counts the user's passkeys with `SELECT ... FOR UPDATE` and inserts
  when the count is under the limit. `FOR UPDATE` locks only the rows that exist when it runs. For a user with no
  passkeys there is no row to lock, so two concurrent adds both count 0 and both insert. With rows present, the
  second add waits for the first to commit, then re-reads only the rows it had locked, not the row the first
  inserted, so both pass at a count of `maxPerUser - 1` as well. Each add then holds one more than the limit
  allows. `MemoryStore` takes a mutex and is not affected.
- **Fixed**: 2026-12-03. `Add` takes a transaction-level advisory lock on the user before counting, as
  `module/device` `DBStore.Add` does (`pg_advisory_xact_lock(hashtextextended('passkey-add:' || user uuid,
  2794))`), so adds of one user run one after another whether or not the user has rows. Test:
  `TestPostgresConcurrentAddsKeepToTheLimit` (12 concurrent adds, a limit of 3, for a user with none and one with
  2, six rounds); before the fix it stored 11 passkeys in the first round.

## BUG-020: a negative timeout setting made the steps it bounds fail at once

- **Reported**: 2026-12-03, by the line-by-line audit of module/session, module/passkey and module/user_photo.
- **Cause**: `withDefaults` of `session.Config`, `passkey.Config` and `user_photo.Config` replaced only a zero
  `OperationTimeout`, and `NewS3Store` only a zero `S3Config.Timeout`. A negative value was kept, and
  `context.WithTimeout` with it returns a context that has already expired. So session propagation and its
  fail-closed delete (`RevokeAll`, `PropagateProfile`), the passkey removal after a failed audit in
  `FinishRegistration`, and user_photo's clean-up after a failed write all ran on a dead context: the fail-closed
  step did not happen. On S3 every request failed, while the `http.Client` took the negative value as no timeout.
- **Fixed**: 2026-12-03. A negative value is refused when the store, relying party, manager or S3 store is made,
  with an error naming the setting. Tests: `TestConfigDefaultsAndValidation` (session), `TestConfigIsChecked`
  (passkey), `TestConfigRefusesBadValues` and `TestNewS3StoreRefusesANegativeTimeout` (user_photo); each accepted
  the value before the fix.

## BUG-019: the FCM drain panicked when a retry-delay setting was 0 or negative, or very large

- **Reported**: 2026-12-03, by the line-by-line audit of module/push_notification.
- **Cause**: `calculateMessageNextRetryTime` and `calculateTopicMessageNextRetryTime` drew their ±10% jitter with
  `crypto/rand.Int(rand.Reader, big.NewInt(2*jitterRange))`. With `FCMMessageMaxRetryDelayInSeconds` or
  `FCMTopicMessageMaxRetryDelayInSeconds` set to 0 or less the delay is capped to 0 or below, the range is 0 and
  `rand.Int` panics (`crypto/rand: argument to Int is <= 0`). The drain calls it after every failed send, in the
  per-application goroutine `Execute` starts with no recover, so the first failed send stopped the process.
  The other end failed too (found in review): with a cap of `math.MaxInt64` seconds (the usual "no cap") and a
  retry count of 31 or more, the delay passed the largest `time.Duration`. At retry 34 twice the jitter range
  overflowed int64 to a negative number and `rand.Int` panicked the same way; from retry 31 the conversion to a
  duration overflowed, so the retry landed at a meaningless time with no back-off (x86_64), or panicked (arm64,
  where the conversion saturates). The drain reaches it once a max retry attempt count is 35 or more.
- **Fixed**: 2026-12-03. Both go through `nextRetryTime`: a delay of 0 or less retries on the next pass, a range
  of 0 adds no jitter, and the delay stops at `maxRetryDelay` (about 146 years, half the largest duration) with
  its +10% jitter included. Test: `TestNextRetryTimeTakesAnyDelaySetting` (panics on the code before the fix with
  a cap of 0 or less; with a cap of `math.MaxInt64` seconds and retry 30 it gave a time past the largest delay).

## BUG-018: creating an organization takes any parent, outside the caller's scope too

- **Reported**: 2026-12-03, by the line-by-line audit of module/user_management.
- **Cause**: `user_management_organization.go` `OrganizationCreate` (`parent_id`), `OrganizationCreateByUid`
  (`parent_uid`) and `OrganizationCreateBulk` (`doOrganizationCreate`, the `parent_id` column) store the parent
  the request names without the scope check the edits got for BUG-015. A member of a non-root organization can
  create organizations under a sibling organization, under one deeper in the tree, or under an id that does not
  exist (the table has no foreign key to stop it); with no parent at all the new organization sits beside the
  root, outside every scope but the root's. (This entry first said `OrganizationEdit` also let a non-root caller
  detach a child by sending `parent_id` null. It did not: dxlib drops a null from `new` before the update, so such
  an edit changed nothing and answered success.)
- **Fixed**: 2026-12-03, on the owner's word that the scope approved for BUG-015 extends to create. The three
  creates check the parent with the rule the edits use (not deleted, in the caller's scope, else 404
  `PARENT_ORGANIZATION_NOT_FOUND`); a create without a parent is refused with 400 `PARENT_ID_REQUIRED` unless the
  caller is a member of the root organization. An edit sending `parent_id` null for a row that has a parent gets
  the same 400, as the owner chose: it says the null is not applied instead of answering success for nothing. A
  bulk upload reads every row and checks every parent before it creates any. Test:
  `TestOrganizationCreateParentIsScopedToTheCaller` (10 cases fail on the code before the fix; "edit sets null
  parent" fails there only for the missing 400, the row was never detached).
- **Follow-up**, 2026-12-03, from review of the fix: an edit that sends the row's own parent back unchanged (a
  client echoing the row it read) is not checked, by id, by uid and as null for an organization without a
  parent; before, the caller's own organization could not be edited that way, since its parent is outside the
  caller's scope (404). Test: `TestOrganizationEditAcceptsTheRowsOwnParentSentBack`.

## BUG-017: the edit handlers wrote the row's id, uid, soft-delete flag and audit fields sent in new

- **Reported**: 2026-12-03, by the line-by-line audit of module/user_management and module/self.
- **Cause**: `OrganizationEdit`, `OrganizationEditByUidHandler`, `DoUserEdit` (behind `UserEdit` and
  `UserEditByUid`) and `SelfProfileEdit` wrote the `new` object of the request into the row as it came (the
  uid edit dropped only `status` and `is_deleted`). When a consuming service declared `new` as a passthrough
  object, or declared one of these fields in it, a request could soft-delete or undelete a row, change its id
  or uid, or rewrite `created_at`, `created_by_*` and `last_modified_by_*`; through `SelfProfileEdit` any
  signed-in user could do so to their own user row. `DoUserEdit` sets no audit fields itself, so what was sent
  was stored.
- **Fixed**: 2026-12-03. The four handlers drop those columns from `new` before writing (the new exported
  `user_management.DropBuiltInRowFields`, `IsBuiltInRowField`) and log the names dropped. No handler in
  module/user_management, module/self or module/password declares an endpoint, so none declares one of these
  fields as a parameter. Tests: `TestOrganizationEditIgnoresBuiltInFields`, `TestDoUserEditIgnoresBuiltInFields`,
  `TestSelfProfileEditIgnoresBuiltInFields`, `TestDropBuiltInRowFields`.

## BUG-016: editing an organization by uid accepted a parent that made it its own ancestor

- **Reported**: 2026-12-03, by the line-by-line audit of module/user_management.
- **Cause**: `user_management_organization.go` `OrganizationEditByUidHandler` turned `parent_uid` into `parent_id`
  without checking where the new parent sits, and `OrganizationEdit` passed `parent_id` on as it came. An
  organization could be made its own parent or the child of one of its descendants, a loop in the tree that
  every walk up the parents then follows. `RoleEditByUid` already refused this for roles.
- **Fixed**: 2026-12-03. Both edits walk up from the new parent and answer 400 `CIRCULAR_REFERENCE` when they
  reach the organization edited; a stored chain that already loops is an error naming where. Test:
  `TestOrganizationEditRefusesAParentThatMakesACycle`.
- **Follow-up**, 2026-12-03, from review of the fix: edit by uid checked only `parent_uid`; a `parent_id` sent
  in `new` beside it, or alone, went to the update unchecked. Now a `parent_id` beside `parent_uid` is replaced
  by the one resolved from the uid, and one sent alone gets the checks of the edit by id (cycle, scope). Test:
  `TestOrganizationEditRefusesAParentThatMakesACycle/by_uid,_parent_id_sent_raw:_its_grandchild`.

## BUG-015: the organization read, edit and delete endpoints served any organization to any caller

- **Reported**: 2026-12-03, by the line-by-line audit of module/user_management.
- **Cause**: `OrganizationSearchPaging` lists only the caller's organization and its direct children (every
  organization for a member of the root organization, id 1), but `OrganizationRead`, `OrganizationReadByUid`,
  `OrganizationReadByName`, `OrganizationEdit`, `OrganizationEditByUidHandler` and `OrganizationDelete` took any
  id, uid or code. A member of one organization, with the privilege for these endpoints, could read, rename,
  re-parent or delete any other organization, and move its own children under one outside its scope.
- **Fixed**: 2026-12-03. Each of them checks the organization named, and a new parent, against the same scope
  as the search; one outside it is answered 404, as if absent, so ids, uids and codes cannot be probed.
  Test: `TestOrganizationEndpointsAreScopedToTheCallersOrganization`.
- **Follow-up**, 2026-12-03, from review of the fix: edit by uid let a raw `parent_id` in `new` move a child
  outside the scope; it is checked now (see BUG-016). Test: the cases `move child under sibling by uid, parent_id
  sent raw` and `... beside parent_uid` of the same test.

## BUG-013: SelfLoginCaptchaV3 panicked when the request carried no pre-key data

- **Reported**: 2026-12-03, by the line-by-line audit of module/self.
- **Cause**: `self.go` `SelfLoginCaptchaV3` read the stored captcha with an unchecked type assertion,
  `aepr.EncryptionParameters["PRE_KEY_DATA"].(utils.JSON)`. On an endpoint type whose decryption step sets no
  `PRE_KEY_DATA` (or sets something else) the handler panicked instead of answering.
- **Fixed**: 2026-12-03. The assertion is checked; a missing or wrong value is an error naming the key and the type
  found. Test: `TestSelfLoginCaptchaV3WithoutPreKeyDataIsAnError`.

## BUG-012: GetOrInitUserPrivilegeVersion panicked without a session store

- **Reported**: 2026-12-03, by the line-by-line audit of module/user_management.
- **Cause**: `user_management_privilege_version.go` used `um.SessionRedis.Connection` without the nil check that
  `IncrementUserPrivilegeVersion` and the other privilege-version functions have, so building a session object
  with no session store wired panicked.
- **Fixed**: 2026-12-03. It answers 0 (no version to compare) when no session store is wired. Test:
  `TestGetOrInitUserPrivilegeVersionWithoutSessionStore`.

## BUG-011: a stored password hash with an empty method element panicked the login

- **Reported**: 2026-12-03, by the line-by-line audit of module/user_management.
- **Cause**: `user_management_user.go` `passwordHashVerify` and `extractSaltMethodFromHash` read the hash method as
  `Value[0]` of the second LV element without checking its length; a damaged or hand-written `user_password` row
  whose method element is empty panicked every login of that user.
- **Fixed**: 2026-12-03. A method element that is not exactly one byte is an error naming its length. Test:
  `TestPasswordHashWithEmptyMethodIsAnError`.

## BUG-010: a login that rehashed the password rewrote every password row of the user

- **Reported**: 2026-12-03, by the line-by-line audit of module/user_management.
- **Cause**: `UserPasswordVerify` and `TxUserPasswordVerify`, on a right password stored with an older hash
  method than `CurrentPasswordHashMethod`, updated `user_password` `WHERE user_id = X`. Every row of the user
  got the current password's hash: the password history was lost, and a row inserted by a concurrent password
  change or reset between the read and the rehash was overwritten with the old password's hash, so the old
  password worked again and the new one did not.
- **Fixed**: 2026-12-03. The rehash updates only the row it verified (`WHERE id = <that row> AND user_id = X`).
  Test: `TestUserPasswordVerifyRehashWritesOnlyTheVerifiedRow` (PostgreSQL, `tools/test-postgres.sh`, which now
  runs `./module/user_management/` too).

## BUG-009: a split report that could not be written went to the alarm channels and the audit, SQL included

- **Reported**: 2026-12-03, by a review of the reset framework in `tools/reset-databases` (611352b) after
  it was pushed; never in a tagged release (v2.2.0, the first with the framework, has the fix).
- **Cause**: `engine.go` `refuseSplit` appended the whole report text to the refusal's detail when the file
  could not be written. The detail goes to `Framework.Alarm` and to the audit, so the migrations' SQL reached
  both.
- **Fixed**: 2026-12-03. The text is printed in the run's output only; the warning and the audit name the path
  and the error. Test: `TestSplitReportThatCannotBeWrittenStaysOutOfAlarmAndAudit`.

## BUG-008: a reset refused at the recheck still left new environment markers

- **Reported**: 2026-12-03, by a review of the reset framework in `tools/reset-databases` (611352b) after
  it was pushed; never in a tagged release (v2.2.0, the first with the framework, has the fix).
- **Cause**: `execute.go` wrote every missing marker (database, object store, Valkey) in transactions of its
  own before the per-database reset transactions began. A reset refused afterwards (the target written to
  after the plan) or rolled back left the new markers behind.
- **Fixed**: 2026-12-03. A database's first marker is written inside its reset transaction, after the recheck
  under the locks (`marker.CreateIn`), so it lands only with the commit. The other stores' first markers are
  written once the databases are committed and before any file. With `--migrate` a database's marker is
  written after its recheck. Test: `TestARefusedResetWritesNoMarker`.

## BUG-007: a reset dropped the extensions installed in public without the plan saying so

- **Reported**: 2026-12-03, by a review of the reset framework in `tools/reset-databases` (611352b) after
  it was pushed; never in a tagged release (v2.2.0, the first with the framework, has the fix).
- **Cause**: `internal/pg` `Clear` drops every user schema with `CASCADE`, `public` included, which drops the
  extensions installed there. The state the plan is made from left extension objects out, so neither the
  plan nor its fingerprint showed them.
- **Fixed**: 2026-12-03. The state lists each extension installed in a schema the reset drops; the plan names
  them as an operation and in the `IRREVERSIBLE` line, and they are part of the fingerprint, so one added after
  the plan stops the reset at the recheck. The carried migrations must create them again; the README says so.
  Test: `TestExtensionsTheResetDropsAreInThePlan`.

## BUG-006: the recheck under the locks could miss a commit made while the reset waited for them

- **Reported**: 2026-12-03, by a review of the reset framework in `tools/reset-databases` (611352b) after
  it was pushed; never in a tagged release (v2.2.0, the first with the framework, has the fix).
- **Cause**: `execute.go` began each reset transaction as `REPEATABLE READ`. Its first statement, the catalog
  query in `pg.LockTables`, fixed the snapshot before `LOCK TABLE` waited for another session. A row that
  session committed during the wait was not seen by the recheck, which then matched the plan, and the reset
  cleared a row the plan never showed.
- **Fixed**: 2026-12-03. The reset transactions are `READ COMMITTED`: the recheck, made once the locks are
  held, reads every committed row. Test: `TestRecheckSeesACommitMadeWhileTheResetWaitsForTheLocks` (another
  session holds an uncommitted insert, commits once the reset waits for the lock; the reset is refused and the
  row stays).

## BUG-005: the reset framework connected in plaintext whatever the sslmode

- **Reported**: 2026-12-03, by a review of the reset framework in `tools/reset-databases` (611352b) after
  it was pushed; never in a tagged release (v2.2.0, the first with the framework, has the fix).
- **Cause**: `framework_run.go` `openPostgres` parsed the connection options alone, so pgx planned TLS for its
  default host (a Unix socket, which has none), then set the TCP host afterwards and cleared the fallbacks.
  `sslmode=require`, `verify-full` and `prefer` all reached a remote database in plaintext.
- **Fixed**: 2026-12-03. `postgresConfig` parses one keyword string holding the options and then the quoted
  host and port (the address wins over a host or port in the options), keeps pgx's fallbacks, and sets the
  user, password and database afterwards. Tests: `TestPostgresConfigKeepsTLSForTheHost` (verify-full: TLS
  with the host as server name; require: TLS; prefer and the default: TLS with a plaintext fallback to the
  same host; disable: none) and `TestPostgresConfigAddressWinsOverTheOptions`, neither making a connection.

## BUG-002: the reset template still asked for Go 1.27.2 after the move to Go 1.27.3

- **Reported**: 2026-10-28, by the after-the-fact review of 9fc5720 and 63c668e (the Go 1.27.3
  move and the x/net and go-jose bumps, pushed without a review).
- **Cause**: 9fc5720 moved go.mod and the template's `golang:` base image to 1.27.3 but missed the
  Prerequisites line of `tools/reset-databases/templates/HOW_TO_USE.template.md`, which 57f98d3 had
  set to "Go 1.27.2 or higher" in the previous Go move. Generated projects told users to install a Go
  older than the one this module's go.mod requires.
- **Fixed**: 2026-10-28. The line asks for Go 1.27.3 or higher. The rest of the range checked out:
  go.mod says go 1.27.3 with golang.org/x/net v0.62.0 and go-jose/v4 v4.1.6, go.sum matches, build,
  vet and `go test -race` pass, and govulncheck, grype, osv-scanner and trivy find nothing but the
  accepted GO-2026-5932.

## BUG-001: v1.73.0 claimed an SBOM it did not carry; v1.73.0 and v1.74.0 had no `sbom/<tag>/` records

- **Reported**: 2026-10-28, by a consumer whose audit needs every release's SBOM. The notes of
  v1.73.0 said "SBOM: dxlib-module-1.73.0.cdx.json (CycloneDX, 117 components)", but the release had
  no asset. v1.74.0 carries its CycloneDX file, but neither release had `sbom/<tag>/` records in the
  repository, and there was no SPDX SBOM or scanner report for either.
- **Cause**: v1.73.0's GitHub release was published (and so made immutable) before the SBOM upload
  ran; GitHub refused the upload with HTTP 422, and the scan summary still went into the notes,
  claiming the file. The `sbom/<tag>/` records were introduced on 2026-10-28, after both releases.
- **Fixed**: 2026-10-28. `sbom/v1.73.0/` and `sbom/v1.74.0/` were scanned from their tags and
  committed (CycloneDX and SPDX SBOMs, the reports of grype, osv-scanner and govulncheck, the tools'
  versions and the accepted findings that applied); the README's Compliance and Security section says
  where the SBOMs are and how to run the scan again. v1.73.0's notes now say the SBOM is not attached
  and point to the records. v1.73.0 stays without an asset: an immutable release takes none. Both
  trees carry the three findings in golang.org/x/net 0.61.0 and go-jose/v4 4.1.5 that main fixed
  afterwards (63c668e), so the records say `findings`; a release from main after that commit is clean.
