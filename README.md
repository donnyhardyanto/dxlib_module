# dxlib_module

Released under the MIT License; see [LICENSE](LICENSE).

## Module path and versions

From v2.0.0 the module path is `github.com/donnyhardyanto/dxlib_module/v2`, as Go requires for a major
version above 1. Take it with

    go get github.com/donnyhardyanto/dxlib_module/v2@v2.2.0

and import its packages under that path, for example
`github.com/donnyhardyanto/dxlib_module/v2/module/session`. A consumer moving from v1.x changes every import
of `github.com/donnyhardyanto/dxlib_module/...` to `github.com/donnyhardyanto/dxlib_module/v2/...` and
replaces the v1 line in its `go.mod`. v1.75.0 is the last v1 release.

v2.0.0 adds, over v1.75.0: Valkey sessions that carry the user's profile (`module/session`, with `module/auth_audit`), passkeys
(`module/passkey`), password login, change and reset (`module/password`), user photos (`module/user_photo`)
and credentials from OpenBao with a PostgreSQL connection that follows them (`module/credentials`).

v2.1.0 adds, over v2.0.0: TLS for `credentials.RedisConnection` (Valkey over TLS, with an optional client
certificate), an append-only PostgreSQL audit sink (`module/auth_audit/pgsink`), dxlib v1.135.0 and every other
dependency at its latest release (klauspost/compress past GO-2026-6865).

v2.2.0 adds, over v2.1.0: the reset framework in `tools/reset-databases` (`Config.Framework`, opt-in):
environment markers in every store, one rules table per environment, a plan before the confirmation,
migrations up and down with a report on split chains, and seed files checked by sha256 in an S3-compatible
store. Existing `resetdb.Config` users are unchanged; the tool's README has the migration note. It
requires dxlib v1.141.0; from v1.136.0 on, dxlib's own WebSocket copy (crypto/rand mask keys) drops
gorilla/websocket v1.5.3 and GO-2026-6278 from the module graph.

v2.2.0 also adds per-tab header tokens, a block on a token mismatch and the client binding in
`module/session` (every rule off in a zero `Config`; once `TabTokenHeader` is set, a mismatch blocks the user
account by default, and the client address only with `BlockClientAddress`; `Store` is unchanged, `Check`, `Resume` and `Unblock` are on
`ValkeyStore` and the new `TabStore`), the general `auth_audit.Warning` and `Alarm`, and mobile device enrolment
(`module/device`). It makes `github.com/fxamacker/cbor/v2` (already in the module graph through go-webauthn) a
direct dependency, for App Attest. FCM service accounts can come from the service's own secret store
(`FirebaseCloudMessaging.ServiceAccountResolver`). Two exported types of `module/push_notification` can no longer
be compared with `==`, and many fixes change what a request is answered: read the table below before upgrading.

## Behaviour changes

Every change a consumer can notice, newest version first. A change on `main` that is not tagged yet is marked
"Unreleased" and goes out with the next tag. In the v2.2.0 rows, "Before" is v2.1.0, except where a row says "On
`main` before v2.2.0": no tagged release had that behaviour. Bug numbers point to
[BUG_HISTORY.md](BUG_HISTORY.md).

| Version | Before | Now | Who is affected | What to do |
| --- | --- | --- | --- | --- |
| Unreleased | `RoleCreate`, `UserCreate`, `UserCreateV2` and `UserCreateWithoutPassword` answered 500 when the database refused a new row for a reason that their checks do not know, for example an identity number in use in `UserCreate`. | They answer 409 `ERROR_DB_DUPLICATE_KEY` for a duplicate key and 422 `ERROR_DB_CONSTRAINT_VIOLATION` for a broken constraint, as an edit of a role does (BUG-091). Only an error of a row that the handler itself makes gets 409 or 422: the role, the user, the two memberships and the password. An error of a callback, and an error at the commit (a deferred constraint), go to the caller as before. | Clients of these handlers that read the status 500 in these cases. | Handle 409 and 422. |
| Unreleased | The module required dxlib v1.141.0. | It requires dxlib v1.142.0. Read the section of that version in dxlib's `MIGRATION.md`. These changes reach a service through the handlers of this module. An edit of a web app, a role or an organization that the database refuses for a duplicate key answers 409 `ERROR_DB_DUPLICATE_KEY`, and for a broken constraint 422 `ERROR_DB_CONSTRAINT_VIOLATION`, not 500. A list request with a filter or a sort order that the table refuses answers 422 `LIST_REQUEST_NOT_ACCEPTED`, not 500. In `filter_key_values`, the operator `in` with an empty list gives no rows, and each operator refuses a column that no list of the table names. `RoleEdit`, `RoleEditByUid` and the edit of an organization by uid answer the columns of the view, not of the table. `SelfPasswordChange`, `UserResetPassword` and `ReregisterUserToken` really lock the row that they change, so a second request for it waits for the first. | Every service: its clients that read the status 500 in these cases, and a page that reads a column that the view does not have. | Add a column that a page needs to the view. In a client, handle 409 and 422. |
| Unreleased | With `OnRoleAfterEdit` set, `RoleEdit` and `RoleEditByUid` answered every column of the role table, and 500 when the database refused the edit. | They answer as without the callback: the columns of the view `v_role`, 409 `ERROR_DB_DUPLICATE_KEY` for a duplicate key and 422 `ERROR_DB_CONSTRAINT_VIOLATION` for a broken constraint (BUG-090). Only an error of the write of the role itself gets 409 or 422. An error of the callback, and an error at the commit (a deferred constraint), go to the caller as before. | A service that sets `OnRoleAfterEdit`. | Nothing, unless a client reads the status 500 or a column that `v_role` does not have. |
| Unreleased | On SQL Server and Oracle, `form_number_management.Generate` gave an error at each call, because the SQL text of these two engines was not valid (BUG-087, BUG-088). | `Generate` gives the numbers, as on PostgreSQL and MariaDB. | Services on SQL Server or Oracle that generate form numbers. | Nothing. The user of the service needs the rights to select, insert and update on `form_number_management.form_number_counters`. |
| Unreleased | Each project had to write the program that runs its schema changes. | `general.RunSchemaChanges` runs the changes that are missing, one runner at a time, and writes them in `general.schema_migration`. `SchemaScript`, `SchemaMigrationScript` and `SchemaFileStatements` are new. | Nobody, until a project uses it. | See "Run the schema changes". |
| Unreleased | `audit_log` and `general` had no SQL text for their tables. Each service made `error_log`, `user_activity_log` and `property` itself, and there was no outbox, seal or archive for the activity log, and no list of the schema changes. | `audit_log.SchemaStatements` and `general.SchemaStatements` give the tables for PostgreSQL, MariaDB, SQL Server and Oracle. New functions write, record, seal, check, archive and read the lines, and keep the list `general.schema_migration`. `DxmAudit.InitWithSchema` is new; `Init` works as before. The text of `PostgreSQLSchema()` adds the column `ip_address_web_app`, which may be empty, to `user_session_detail`. | Nobody, until a service uses the functions. The column: a service that runs the text of `PostgreSQLSchema()` again. | See "Activity record" and "Settings and schema changes". A database that has its own `audit_log.user_activity_log` cannot take the new one beside it. |
| Unreleased | On MariaDB, `OrganizationIdsFragment`, `RoleNamesTextFragment` and `RoleNameidsTextFragment` of `user_management`, and `form_number_management.Generate`, looked for their tables in a database with the name `user_management` or `form_number_management`. dxlib has each table in the database of the connection, under one name with the dot in it, such as `` `user_management.role` ``. A service with only these tables got error 1146 (BUG-086). | The three fragments and `Generate` use the tables that dxlib uses. One set of tables is enough. | Services on MariaDB that made a second set of tables, or whose database has the name `form_number_management` or `user_management`: the second set is not read any more. | Before the upgrade, stop the service and move the counters in use: `` RENAME TABLE form_number_management.form_number_counters TO <database>.`form_number_management.form_number_counters` ``. When a table with the new name is there already, look at its rows and take it away first. With an empty table the numbers start again, and a number that was given before is given a second time. After the upgrade, make each view with a fragment in it again, because a view keeps the old names. Then the second set of the `user_management` tables can go. |
| Unreleased | On MariaDB and Oracle, `UserDelete`, `UserSuspend`, `UserActivate` and `UserUndelete` failed for each user with `USER_IS_DELETED_NOT_FOUND`, and a session went on in an organization with `is_deleted` set and another status than `DELETED` (BUG-085). | `is_deleted` counts as a boolean, a number or a text. The four handlers work, and such a session gets 403 `ORGANIZATION_DELETED`. When `is_deleted` of an organization says something else, the sign-in gets 503 `SESSION_CREATE_FAILED` and a request 503 `SESSION_REFRESH_FAILED`. | Services on MariaDB or Oracle. On PostgreSQL and SQL Server a boolean column works as before. | Look for organizations with `is_deleted` set and another status than `DELETED`: their users lose access. |
| Unreleased | A password change or reset ended no session of `module/self`, so a person with a stolen session key kept the access (BUG-083). | `SelfPasswordChange` and `SelfPasswordChangeV2` end each other session that `module/self` made for the user, and `UserResetPassword` ends all of these. Such a session gets 401 `SESSION_EXPIRED` at its next request. When the session store does not answer, the new password is not saved and the answer is 503 `ACCESS_CHANGE_NOT_SAVED`; when it stops just after the save, 503 `ACCESS_CHANGE_SAVED_SESSIONS_NOT_ENDED`. `UserPasswordId` and `TxUserPasswordId` are new. | Every service that uses these handlers. A session from before the upgrade also ends at the first change of the user's rights, because nothing says which password it was made with. | In a client, let the user sign in again after the 401. Where your own code calls `TxUserPasswordCreate` for an existing user, call `RaiseUserPrivilegeVersion` as the last step of the transaction and again after the commit. In your own code that makes a session again with `RegenerateSessionObject`, keep `user_password_id` of the old session. The sessions of `module/session` (passkey, OpenID Connect, `module/password`) go on: after `UserResetPassword`, call `RevokeAll` of its `session.Store` with the `uid` of the user. |
| Unreleased | `UserCreateBulk` gave the role with the id 1 to a user whose line has no `role_id`. Where that is the role of the superadmin, the user got each privilege (BUG-082). | There is no default role. The upload stops at the line with 422 `ROLE_ID_MISSING` and its number. The users of the lines before it stay. | Clients that send a file without the column `role_id`, or with an empty value in it: this worked before. | Add `role_id` to each line. Look for users with the role 1 who came from a file. |
| Unreleased | A user with a password from a reset or a file could work with it for all time: `module/self` did not look at `must_change_password` (BUG-081). | `RefuseUntilPasswordChanged` of `DxmSelf` is new and off. When it is on, such a user can sign in, and gets 403 `PASSWORD_CHANGE_REQUIRED` on each endpoint with a privilege until the password is changed. When the user's row does not say true or false in `must_change_password`, the sign-in gets 503 `SESSION_CREATE_FAILED` and a request 503 `SESSION_REFRESH_FAILED`. | Nobody, until a service sets it. | Before you set it, give the endpoint of the own password change the session check and no privilege, and check that your table of the users has the column. |
| Unreleased | `UserCreateBulk` gave a role and did not call `OnUserRoleMembershipAfterCreate`, so a service that has data beside a role had none for these users (BUG-080). | The hook runs for each line, in its transaction, with the request of the upload. When it returns an error, that user is not saved and the upload stops with 422, or with the answer that the hook wrote. | A service that sets this hook and uses `UserCreateBulk`. | Check that the hook works for a request without the parameters of your other handlers. It does not get the columns of the line. |
| Unreleased | The users of a suspended organization got 403 on an endpoint that only reads when its privilege is in small letters, such as `app-a.job.read` (BUG-079). | A last part `read`, `list` or `download`, or one that starts with `read_by_`, counts as reading too. Names in capitals work as before. | Services with such names: users of a suspended organization can read there now. | Look for a privilege with such a name on an endpoint that writes. Write `app-a.report.download`, not `app-a.job.report_download`. |
| Unreleased | Each handler that makes a user stored a password, and no handler wrote `user_identity`. So a service wrote SQL to let a user sign in with Google or Microsoft 365. | Three handlers are new. `UserCreateWithoutPassword` makes a user without a password. `UserIdentityCreate` adds the link of a user to an account at a provider, and `UserIdentitySoftDelete` removes it. `CallerMustHoldGivenPrivileges` covers the first two. `UserCreate`, `UserCreateV2` and `UserCreateBulk` work as before. | Nobody, until a service gives them an endpoint. | See "Users who sign in with a provider". Give each endpoint a privilege. |
| Unreleased | The design of user management was in no one place. | [docs/user-management.md](docs/user-management.md) is new: the model, the ways to sign in, the check of a request, the rules to switch on, the steps for a new service and for one with its own user tables, and the menu. No code changes. | Nobody. | Read it before you start a service. |
| Unreleased | `user_management` read the table `menu_item` for the menu of a session, and had no function that fills it. Each service wrote SQL for it. | `MenuSynchronize` writes the privileges and the menu that a service lists in its code. `MenuItemCreate`, `MenuItemEdit`, `MenuItemMove`, `MenuItemDelete` and `MenuItemList` are the handlers of a menu page. The text of `PostgreSQLSchema()` has a new unique index, `menu_item_nameid_key`: two menu items that are not deleted cannot have the same `nameid`. | Nobody, until a service uses the functions. The index: a service that runs the text again. | See "Menu". Before you run the text again, look for a double `nameid`; the text fails on one, and that section has the query. |
| Unreleased | When the global store did not answer, `self` took the system as not in maintenance, and the log said nothing (BUG-057). | A warning `SYSTEM_MODE_UNKNOWN` is in the log, at most once a minute. `RefuseWhenSystemModeUnknown` of `DxmSelf` is new and off. When it is on, each request of a signed-in user, each sign-in and `SelfSystemModeIsMaintenance` answer 503 `SYSTEM_MODE_UNKNOWN` then, also for a user who can set the mode. | A service whose global store fails or was never connected sees the warning. The 503: nobody, until a service sets it. | See "Maintenance mode when the global store fails". |
| Unreleased | An edit in `user_management` did not see a field of `new` in capitals, such as `PARENT_ID` or `STATUS`, so it went around the checks of scope, circle and status (BUG-061). | `OrganizationEdit`, `OrganizationEditByUidHandler` and `UserEdit` read the names that they check in any letter case, also with the table name in front. Two fields for one column are answered 400 `FIELD_SENT_TWICE`. | A service whose `new` is a passthrough object, with clients that send such names. | Send column names in small letters, each one time. |
| Unreleased | The filter of the fields that a request cannot set did not know a name with the table in front, such as `organization.is_deleted` or `user.status` in `new`. PostgreSQL refused such a name, with a 500 (BUG-076). | `rowfields.IsBuiltIn` and `Drop`, `user_management.IsBuiltInRowField` and `DropBuiltInRowFields`, and `SelfProfileEdit` compare the last part of the name. The field is ignored with a warning in the log, and the other fields are saved. This is so in the edits of an organization, a user, the own profile, and an app and a page of `module/webapp`. | A service whose `new` is a passthrough object, with clients that send such names, or that calls these functions with names that have a dot. | Send column names without the table. |
| Unreleased | A new user could get a deleted organization or a deleted role, a user could get a deleted role, and a role could get a deleted parent (BUG-064). A deleted user, or a user in a deleted organization, could get a role (BUG-073). A deleted role could get a privilege, and a role a deleted privilege, which then worked in a session (BUG-074). | These are refused: 400 `ORGANIZATION_NOT_FOUND` or `ROLE_NOT_FOUND` from `UserCreate` and `UserCreateV2`, 422 from `UserCreateBulk`, 404 `ROLE_NOT_FOUND`, `ORGANIZATION_NOT_FOUND` or `USER_NOT_FOUND` from `UserRoleMembershipCreate`, 422 `ROLE_NOT_FOUND` or `PRIVILEGE_NOT_FOUND` from `RolePrivilegeCreate`, and 404 `PARENT_ROLE_NOT_FOUND` from `RoleCreate` and `RoleEditByUid`. | Services that delete such rows and still give them. A deleted privilege that a role has already stays in use. | Restore the row first, or give another one. Take a privilege away from its roles when you delete it. |
| Unreleased | The bulk create of users cut the fraction of an XLSX number, so the id 2.7 gave role 2 (BUG-063). An empty column name in a CSV file moved the later values to other columns, and the answer for a file without a header had no reason (BUG-062). | An id with a fraction is answered 422. A CSV column without a name is left out with its values, for users and organizations, and the answer has the reason. | Clients that send such files. | Correct the ids in the file. |
| Unreleased | `RoleEdit` and `RoleEditByUid` ignored `organization_types` in a passthrough `new`, and `RoleEditByUid` did not find a circle when the view of the roles has no `absolute_path` (BUG-071). | The list is saved. A value in it that is not a text is answered 400 `INVALID_ORGANIZATION_TYPES`. A circle is found through `parent_id` and answered 400 `CIRCULAR_REFERENCE`. | A service whose `new` is a passthrough object: a list that a client sends already is saved from now on. | Check what your clients send in `organization_types`. |
| Unreleased | A session that was deleted while a request loaded its new rights, or while `SelfLoginToken` or `SelfUpdateLanguage` changed it, was stored again and lived on (BUG-072). When the store did not write at such a refresh, the log said nothing (BUG-067). | It stays ended. `SelfLoginToken` and `SelfUpdateLanguage` answer 401 `SESSION_NOT_FOUND`; another request finishes, and the next one gets 401. A write that fails is a warning, `SESSION_NOT_STORED` or `SESSION_NOT_DELETED`. | Every service that uses these handlers. A test double of `SessionRedis.Connection` now needs `SetXX`. | Nothing. |
| Unreleased | A bearer value `privilege_version:<user id>` gave the privilege version of that user a lifetime. After its end, an old session could have removed rights again (BUG-058). | Such a value is answered 401 and is not read. `user_management.IsPrivilegeVersionKey` is new. | Every service that uses `MiddlewareUserLoggedAndPrivilegeCheck` or `SessionKeyToSessionObject`. | Nothing. In your own code that reads a session key of a client from `SessionRedis`, refuse a key for which `IsPrivilegeVersionKey` is true. |
| Unreleased | The password sign-in and the password change of a user who has no password answered 500 (BUG-065). A pre-login with a bad public key answered 500, and a configuration that was not loaded was a panic (BUG-068). | The first is answered 401, as for a wrong password; `user_management.ErrUserPasswordNotFound` is new, with the text of before. A bad key is answered 400 `INVALID_PUBLIC_KEY`. A configuration that is not loaded is the error `CONFIGURATION_NOT_LOADED` with its name. | Clients that handle the 500. | Nothing. |
| Unreleased | `UserUndelete` always answered 404 `USER_NOT_FOUND` (BUG-059). `UserCreate`, `UserCreateV2` and `PrivilegeCreate` stopped with a panic when the endpoint does not declare a parameter (BUG-060). `UserCreate` and `UserCreateV2` answered 400 `ORGANIZATION_NOT_FOUND` or `ROLE_NOT_FOUND` when the database failed, and an avatar download did not log why it failed (BUG-066). | `UserUndelete` makes the user active again. An optional parameter that is not declared is left out, and a mandatory one is answered 400. A failure of the database is answered 500. The error of an avatar download has the cause; its answer is the same. | Services that use these handlers. | Before you open `UserUndelete`: the roles and organizations of the user come back too, unless your service removed them at the delete. |
| Unreleased | In `module/session`, `Rotate` could leave the session list of a user in Valkey without an end (BUG-069), and a read at the same time as `InvalidateProfiles` could store the old rights again (BUG-070). | The list keeps its lifetime. A profile that was read before the invalidation is not stored and is read again. `Get` returns an error when this happens three times in one read. | Every service that uses the Valkey store. | Nothing. The ACL user needs no new command. While copies of the old version still run beside the new one, the old copies can still store the old rights. |
| Unreleased | The menu in `menu_tree_root` of a session, made by `self.DxmSelf.RegenerateSessionObject`: a top item was there also without the right for it (BUG-052), the top items had another order at each sign-in (BUG-053), `children` was a JSON object below the second level (BUG-054), one of two items with the same `item_index` was lost (BUG-055), and an empty menu could be `null`. A deleted parent stopped the sign-in (BUG-050), and a circle in `parent_id` stopped the whole service (BUG-051). | An item is there when the user has its privilege or when an item below it is there, so a user without any right gets an empty list. `children` is a list at each level, sorted by `item_index` and then `id`. A row with a fault in `parent_id` or without `item_index`, and the rows below it, are left out, and a warning in the log has each id and the reason. | Every service that uses the sign-in handlers; clients that read `children` as an object; an `OnCreateSessionObject` that reads `menu_tree_root`, where `children` is now `[]*utils.JSON` at each level. | In a client, read `children` as a list at each level. Give a top item that every user must see, for example a home page, a privilege that every role has: without a privilege it goes away. A live session keeps its menu until its next reload or sign-in. |
| Unreleased | `module/oidc_sign_in` had no rules for Microsoft 365, so no user got a first link there. | `Config.Microsoft` is new and off: the sign-in with Microsoft 365 (Entra ID) for the accounts of one tenant, linked by `tid` and `oid`. | Nobody, until a service sets it. | See "Microsoft 365" under "Sign in with OpenID Connect". |
| Unreleased | The module signed a user in with a password or a passkey only. | `module/oidc_sign_in` is new: the sign-in with an OpenID Connect provider, for example Google. The module now needs `github.com/coreos/go-oidc/v3` (Apache-2.0) and, directly, `golang.org/x/oauth2` (BSD-3-Clause). | A service that wants this sign-in; the others see no change. | See "Sign in with OpenID Connect". |
| Unreleased | The module took OpenTelemetry v1.47.0. Its trace and metric exporters could lose a batch for one malformed text, wait without end on a bad `Retry-After` of the collector, and write a malformed header setting to the log (GHSA-49pp-h3pg-v763, GHSA-fjhj-hvgg-j937, GHSA-g3pw-h497-xqr9). With `OTEL_EXPORTER_OTLP_INSECURE=true` they sent plain text to an `https://` endpoint. | OpenTelemetry is v1.48.0, which fixes these. The scheme of `OTEL_EXPORTER_OTLP_ENDPOINT` wins over `OTEL_EXPORTER_OTLP_INSECURE`: an `https://` endpoint always gets TLS. | A service that has OpenTelemetry on and sets an `https://` endpoint together with `OTEL_EXPORTER_OTLP_INSECURE=true`. | Write `http://` in the endpoint when the collector takes plain text. |
| Unreleased | `user_management` let a caller give any role and add any privilege to a role, also a right that the caller does not have. | `CallerMustHoldGivenPrivileges` of `DxmUserManagement` is new and off. When it is on, `UserRoleMembershipCreate`, `UserCreate`, `UserCreateV2`, `UserCreateBulk`, `UserUndelete` (BUG-075) and `RolePrivilegeCreate` answer 403 `PRIVILEGE_NOT_HELD_BY_CALLER` to a caller who does not have each privilege that is given. | Nobody, until a service sets it. | See "Rules for giving and taking roles". |
| Unreleased | `user_management` let the last active user of an important role lose it, so that nobody could manage the service any more. | `ProtectedRoleNameIds` of `DxmUserManagement` is new and empty. A change that takes a role in it away from its last active user is answered 409 `LAST_PROTECTED_ROLE_HOLDER`, and a change of its nameid 409 `PROTECTED_ROLE_NAMEID`. | Nobody, until a service sets it. | See "Rules for giving and taking roles". |
| Unreleased | `user_management` had no handler that deletes a role. A service called `Role.RequestSoftDelete` and raised the privilege versions itself. | `RoleDelete` (parameter `id`) and `RoleDeleteByUid` (parameter `uid`) mark a role as deleted and make the live sessions of its users reload. They answer 503 `ACCESS_CHANGE_NOT_SAVED` when the session store does not answer. | Nobody, until a service uses them. | Use them in place of `Role.RequestSoftDelete` and `Role.RequestSoftDeleteByUid`, which do not know the protected roles. |
| Unreleased | `self` `SelfProfileEdit` wrote `loginid`, `status`, `must_change_password`, `loginid_sync_to`, `ldap_loginid`, `is_organic` and `is_avatar_exist` of `new` into the user's own row when the endpoint let them through (BUG-049). | These fields are dropped from `new`, in any letter case, and the names dropped are logged as a warning. The other fields are saved and the answer stays 200. Every other column is still written, the identity card columns and a service's own columns included. | A service whose `new` is a passthrough object or declares one of these fields. An endpoint that declares only other fields sees no change. | Declare in `new` only what a user may change. A service that lets users change their own login id does it in a handler of its own. |
| Unreleased | `user_management` `PreKeyUnpack` and `PreKeyUnpackCaptcha` read the pre-key and never deleted it, so a copy of an encrypted message was accepted again, for up to five minutes after it was made, and one pre-key opened any number of new messages while it was in the store (BUG-048). | The first valid message deletes its pre-key. A second use, a copy included, gets `PREKEY_NOT_FOUND`, and so does the slower of two requests at the same time. When the delete fails, the message is refused with `PREKEY_NOT_DELETED`. A message that is not valid leaves the pre-key in place. | Clients of `SelfConfiguration` and `SelfPasswordChange`, which answer 422 to a second use and to a failed delete. Clients of `UserCreate`, which answers 404 `PREKEY_NOT_FOUND` to a second use, as it already did for an expired pre-key, and 500 to a failed delete. Services that call the two functions, for example in `api.OnE2EEPrekeyUnPack` for the sign-in handlers; a handler of your own that returns the error as it is answers like `UserCreate`. | A client gets a new pre-key for each message: also before it sends again after a network error, a wrong password, a refused new password or a wrong captcha. For `UserCreate` it gets a new pre-key and encrypts the password again after each refusal that follows the opening of the password: `INVALID_PASSWORD_FORMAT`, `USER_ALREADY_EXISTS`, or an error of the database or a callback. A request that is refused before that, for a missing mandatory parameter, the organization or the role, leaves the pre-key in place. The user of `PreKeyRedis` needs the right to run `DEL`. A service whose `api.OnE2EEPrekeyUnPack` reads the pre-key store itself is not covered: let it call these functions, or delete the pre-key there and go on only when the delete removed it. |
| Unreleased | A role that was marked as deleted still gave its privileges at sign-in and at the reload of a session, because its memberships and its `role_privilege` rows stay (BUG-047). | `RegenerateSessionObject` skips a role that is deleted or has no row. It gives no privilege and is not in `user_role_memberships`. `permission_table.ReadGrants` leaves out a deleted role too. The links stay, so a role that is restored gives its privileges again. | Every service that deletes roles; users who hold a role that is deleted already lose its privileges at their next sign-in or reload. | A live session keeps the right until it is reloaded. `RoleDelete` ends that. Around `Role.RequestSoftDelete`, call `RaisePrivilegeVersionForRole` before it and refuse the request on an error, then call it again after it. In a transaction of your own, call it as the last step before the commit, roll back on an error, and call it again after the commit. Call it also after you restore a role. |
| Unreleased | `OrganizationIdsFragment`, `RoleNamesTextFragment` and `RoleNameidsTextFragment` of `user_management` also listed an organization or a role that was taken away from the user (BUG-046). | They skip a membership that is marked as deleted, and an organization or a role that is itself marked as deleted. | Services that put these fragments in a view or a query of their own. | Make the view again with the new text: a view that exists keeps the old one. The organization fragment now reads `user_management.organization` too, so the owner of the view needs the right to read it. |
| Unreleased | `user_management` had no callback for a role. A service with data of its own beside a role copied `RoleCreate` and the edit handlers to save both together. | `OnRoleAfterCreate` runs in `RoleCreate`, and `OnRoleAfterEdit` in `RoleEdit` and `RoleEditByUid`. Each gets the request, the open transaction and the saved role as `v_role` gives it. An error from it leaves no new role and no change, and goes to the caller. An edit that names no column of the role still sets its `last_modified_at` and user, and runs `OnRoleAfterEdit`. | Nobody, until a service sets one of them. | Set them before the service answers requests. Write your own table with the transaction you get. To refuse with a status of your own, return the error of `aepr.WriteResponseAndNewErrorf`. Never write a success answer: the handler does that after the commit. |
| Unreleased | Each service wrote the tables of `user_management` by itself. | `DxmUserManagement.PostgreSQLSchema()` gives the SQL that makes them on PostgreSQL. `Init` does not run it. | A new service; an existing one sees no change. | See "Tables of user management". Do not run it on a database whose `user_management` tables have another origin: it leaves those tables as they are. |
| Unreleased | `user_management` `Init` gave `UserOrganizationMembership` and `UserRoleMembership` the unique keys of one organization for each user (`user_id`; `user_id, role_id`), whatever `UserOrganizationMembershipType` said. | The keys follow the type that is set when `Init` runs. With `MULTIPLE_ORGANIZATION_PER_USER`, the default, both have `organization_id` too. `SetUserOrganizationMembershipType` is new and changes the type and the keys after `Init`. | Only services that call dxlib's `...WithValidation` functions on these two tables; the handlers of this module do not. | In a service with one organization for each user, set the type before `Init` or call `SetUserOrganizationMembershipType`. A type that is set in the field after `Init` does not change the keys. A create `...WithValidation` on these two tables now needs `organization_id` in its data unless the type is `SINGLE_ORGANIZATION_PER_USER`. |
| Unreleased | When the session store did not answer, `user_management` `UserSuspend`, `UserDelete`, `UserEdit`, `UserRoleMembershipSoftDelete`, `UserRoleMembershipHardDelete`, `OrganizationEdit` and `OrganizationDelete` saved the change and logged a warning, and a live session kept the access that was taken away (BUG-041). | Nothing is saved and the answer is 503 `ACCESS_CHANGE_NOT_SAVED`, also when `SessionRedis` is set but not connected. When the store stops answering just after the change is saved, the answer is 503 `ACCESS_CHANGE_SAVED_SESSIONS_NOT_ENDED`; for the two organization handlers, whose answer is written by then, it is an error in the log. `RaiseUserPrivilegeVersion`, `RaisePrivilegeVersionForRole` and `RaisePrivilegeVersionForOrganization` are new and return the error. The `Increment...` functions still only log it. | Every service that uses these handlers, or that takes access away itself and calls an `Increment...` function; clients of the handlers. | Where your code takes access away, call the `Raise...` function as the last step of the transaction and roll back on an error, then call it again after the commit. In a client, send the request again after 503 `ACCESS_CHANGE_NOT_SAVED`, and show the `next` text of the other one. |
| Unreleased | When the service's `OnCreateSessionObject` returned no session and no error, the six sign-in handlers answered 200 with a session key that did not work, and `SelfLoginToken` signed the user out (BUG-042). | `RegenerateSessionObject` returns an error. The answer is 503 `SESSION_CREATE_FAILED`, and 503 `SESSION_REFRESH_FAILED` from `SelfLoginToken`, whose user keeps the session. | Services whose `OnCreateSessionObject` can return no session and no error; code that calls `RegenerateSessionObject`. | Return the session object or an error from `OnCreateSessionObject`, never neither. |
| Unreleased | When the session store failed, the sign-in handlers, `SelfLogout` and the language update answered 500, and the live session key was in the log and could be in the answer (BUG-043). | The key is in neither. The answer is 503: `SESSION_CREATE_FAILED` from a sign-in, `SESSION_REFRESH_FAILED` from `SelfLoginToken` and the language update, `SESSION_DELETE_FAILED` from `SelfLogout`. | Every service that uses these handlers; clients that handle the 500. | In a client, send the request again a moment after the 503. After `SESSION_DELETE_FAILED` the session may still be open. Treat session keys in old logs as credentials. |
| Unreleased | A user or organization suspended or deleted while a sign-in was under way got a session that looked current (BUG-044). | A sign-in reads both rows again after the privilege version. The answer is 403 `USER_SUSPENDED` for a user who is not active, 403 `ORGANIZATION_DELETED` or `ORGANIZATION_NOT_FOUND`, and 401 `SESSION_EXPIRED` for a user without a row. In `SelfLoginToken` these also end the session. | Every service that uses the sign-in handlers, above all one with its own `OnAuthenticateUser`: its users are now checked too. | With an `OnAuthenticateUser`, make sure that each user it accepts has a row in the user table with the status `ACTIVE`, and that the organization it returns has a row. In your own code that calls `RegenerateSessionObject`, read the privilege version before the rows. |
| Unreleased | Without `system.sessions.session_ttl_in_seconds` in the configuration, `self.DxmSelf.MiddlewareUserLoggedAndPrivilegeCheck` answered 401 `SESSION_EXPIRED` (BUG-045). | The answer is 500 `SESSION_CONFIGURATION_INVALID`, and the log names the setting. `SessionKeyToSessionObject` returns an error that holds an `api.DXAPIError` then. | Services with a wrong or missing session configuration. | Set `system.sessions.session_ttl_in_seconds` to a whole number of seconds. |
| Unreleased | `self.DxmSelf.RegenerateSessionObject` read the privilege version after the rights, so a right taken away between the two reads of a sign-in stayed in use in the new session (BUG-040). | The version is read first, and the next request refreshes such a session. | Every service that uses the sign-in handlers or calls `RegenerateSessionObject`. | Nothing. |
| Unreleased | When `RegenerateSessionObject` or the service's `OnCreateSessionObject` returned an error at sign-in, `SelfLogin`, `SelfLoginV2`, `SelfLoginCaptcha`, `SelfLoginCaptchaV2`, `SelfLoginCaptchaV3` and `SelfLoginToken` answered 401 `SESSION_KEY_EXPIRED` with the error's text, a database query included (BUG-039). | The answer is 503 `SESSION_CREATE_FAILED`, and 503 `SESSION_REFRESH_FAILED` from `SelfLoginToken`, whose user keeps the session. It carries an `error_log_ref`; the full error is in the log only. | Every service that uses these handlers, above all one whose `OnCreateSessionObject` returns an error to refuse a sign-in or to tell the client something; clients that read the 401. | In a client, show a 503 `SESSION_CREATE_FAILED` as a fault of the server and let the user start the sign-in again. In an `OnCreateSessionObject` that refuses a sign-in on purpose, write the answer yourself (`aepr.WriteResponseAndNewErrorf`) and return its error: the first answer written is the one sent. |
| Unreleased | When the session store did not answer the read of the session, `self.DxmSelf.MiddlewareUserLoggedAndPrivilegeCheck` answered 401 `SESSION_EXPIRED`, so a client that signs out on 401 did so in an outage of the store (BUG-038). | The answer is 503 `SESSION_REFRESH_FAILED` and the stored session is not changed. `SessionKeyToSessionObject` returns an error that holds an `api.DXAPIError` then. An absent or unreadable session is answered 401 as before. | Every service that uses this middleware or calls `SessionKeyToSessionObject`; clients that handle a 503. | In code that calls `SessionKeyToSessionObject`, answer an error that holds an `*api.DXAPIError` with `aepr.WriteResponseAsInternalServerError`, not with 401. In a client, handle the 503 as in the BUG-035 row below. |
| Unreleased | When the session store did not answer the read of a user's privilege version, `user_management` `GetOrInitUserPrivilegeVersion` answered 1, so `self.DxmSelf.MiddlewareUserLoggedAndPrivilegeCheck` took a session made at version 1 as current and let the request go on with the old rights (BUG-037). | The request is refused with 503 `SESSION_REFRESH_FAILED` and the stored session is kept. `ReadOrInitUserPrivilegeVersion` is new and returns the error; `GetOrInitUserPrivilegeVersion` is deprecated, logs the error and answers -1. `RegenerateSessionObject` returns an error when the version cannot be read, so a sign-in is refused then, as in the BUG-039 row above. | Every service that uses this middleware or the sign-in handlers; code that calls `GetOrInitUserPrivilegeVersion`. | Call `ReadOrInitUserPrivilegeVersion` in its place and refuse the request on an error. A `privilege_version:<user id>` value that is not a number now refuses that user's requests until it is deleted. |
| Unreleased | When the rights had changed and the user or organization row could not be read (a database error), the middleware answered 401 `SESSION_EXPIRED` or 403 `ORGANIZATION_NOT_FOUND` and deleted the stored session, so the user had to sign in again after a database outage (BUG-036). | The request is refused with 503 `SESSION_REFRESH_FAILED`, the stored session is kept, and the next request tries again. A row that is really absent is answered as before, and the session ends. | Every service that uses this middleware; clients that handle a 503. | In a client, handle the 503 as in the BUG-035 row below. |
| Unreleased | When the rights of a signed-in user had changed and `self.DxmSelf.MiddlewareUserLoggedAndPrivilegeCheck` could not reload the session, because `RegenerateSessionObject` or the service's `OnCreateSessionObject` returned an error, or the hook returned no session and no error, the request went on with the old session and the old rights (BUG-035). | The request is refused with 503 `SESSION_REFRESH_FAILED`. The answer says what to do and carries an `error_log_ref`; the full error is in the log only. The stored session is kept, and the next request tries the reload again. | Every service that uses this middleware, above all one whose `OnCreateSessionObject` can return no session and no error; clients that handle a 503. | Return the session object or an error from `OnCreateSessionObject`, never neither. In a client, send the request again a moment after a 503 with this reason and keep the user signed in; a 503 `SYSTEM_UNDER_MAINTENANCE` is another case. |
| Unreleased | When the rights had changed and the new ones did not allow the endpoint, the middleware refused the request but stored the reloaded session without the fields `OnCreateSessionObject` adds, and later requests used it (BUG-034). | A refused request stores no session; the next request reloads it. | Services that set `OnCreateSessionObject`. | Nothing. A session stored without the fields before the upgrade is replaced at the user's next change of rights or sign-in. |
| Unreleased | For a user whose row has no `language` (NULL, or no such column), the endpoint of a right that was taken away stayed open until a request the user was still allowed to make reloaded the session. A sign-in endpoint that has `Privileges` answered such a user without the right 401 `SESSION_KEY_EXPIRED` (BUG-033). | A missing language counts as `id`. The removed right is refused at once with 403, and such a sign-in is answered 403 `USER_ROLE_PRIVILEGE_FORBIDDEN`. | Services that have users without a language; clients that read the 401 of such a sign-in endpoint. | Handle the 403 at sign-in where an endpoint of yours has `Privileges`. |
| v2.2.0 | `push_notification.FirebaseCloudMessaging` and `push_notification.DxmPushNotification` could be compared with `==` and used as map keys. FCM service accounts came only from the `RAW`, `FILE`, `ENV` and `VAULT` sources. | `FirebaseCloudMessaging` has two new fields, `ServiceAccountResolver` (a function) and `ClientOptions` (a slice), so neither type can be compared any more (`DxmPushNotification` holds the first one). Both fields are optional; left nil, the four sources work as before. An FCM drain that cannot create an application's Firebase client logs an error, not a warning. | Code that compares values of these two types with `==`, uses them as map keys or passes them where a comparable type is required: it no longer compiles, or panics when they are compared through an interface. Services that alert on logged errors. | Compare pointers to them, or the fields you need. |
| v2.2.0 | `self.DxmSelf.MiddlewareRequestRateLimitCheck` keyed the endpoint rate limit (login, pre-login, captcha) on the whole `X-Forwarded-For` header when the request had one, from the transport or from the encrypted payload's header, so a client got a new bucket by sending a new value; without the header it keyed on `RemoteAddr` with its port, so each new connection got a new bucket (BUG-014). | The key is the TCP peer's address without its port. `X-Forwarded-For` is read only from the transport header and only when the TCP peer is in the new setting `system.rate_limit.trusted_proxies` (empty by default); the key is then the right-most address that is not a trusted proxy. A header that is not used gives a warning naming the setting, at most once per peer address and hour. An invalid entry in the setting refuses rate-limited requests with 500 `RATE_LIMIT_TRUSTED_PROXIES_INVALID`. Counters and blocks stored under the old keys (`ip:port` or a header value) are not read after the upgrade. | Every service that registers endpoints with a rate-limit group. A deployment behind a reverse proxy or load balancer MUST set the list, or all its users share one bucket, the proxy's address, and are refused together once it is full. | Behind a proxy: set `system.rate_limit.trusted_proxies` to the proxy's addresses before deploying, and make sure the proxy appends the client's address to `X-Forwarded-For`. Without a proxy: nothing. See "Endpoint rate limit and trusted proxies". |
| v2.2.0 | v2.1.0 required dxlib v1.135.0. | It requires dxlib v1.141.0, so a consumer gets the changes of dxlib v1.136.0, v1.137.0, v1.138.0, v1.139.0, v1.140.0 and v1.141.0 at once. v1.136.0: `websocket/client` and `api` use dxlib's `websocket/gorillaws`, not `github.com/gorilla/websocket`. v1.137.0: `db.Count` takes a bound HAVING (`nil`, not `""`); `ModelDBTable.Delete` takes the engine (`Delete(db, dbType, where)`); `db.SQLExpression` is keyed (`{Expression: ..., Arguments: ...}`) and cannot be compared with `==`; every update refuses an empty WHERE (`UPDATE without WHERE clause is not allowed`); `db.Update` on SQL Server returns the values after the update (`OUTPUT INSERTED`); rows written by an endpoint open to anyone hold `-1`/`ANONYMOUS`, not `0`/`SYSTEM`; an endpoint that declares a built-in security field (`is_deleted`, `created_at`, `last_modified_at`, `created_by_*`, `last_modified_by_*`) as a parameter outside `filter_key_values` and `order_by` stops the service at startup (`BUILT_IN_SECURITY_FIELD_DECLARED_AS_PARAMETER`); Oracle salted hash columns and Oracle `CreateDatabase` users need a data step. v1.138.0, with breaking changes of its own: `object_storage.DXObjectStorage.Client` is dxlib's `*object_storage.S3Client` (no minio-go), and the `MINIO_*` error strings, the `Minio` type value and `"minio"` are `OBJECT_STORAGE_*`, `S3` and `"s3"`; `SQLBuildWhereInClauseStrings` and `SQLBuildWhereInClauseInt64` are removed; the `databases/models` session configuration helpers return errors and take a held connection; `StateDiagramInterface` matches `*StateDiagram` (`SetState` and `Action(actionNameId, actorNameId)` return `error`, and `ActionTo` is new); encrypted columns and MariaDB view names of `databases/models` change. This module's own code and the `ImageObjectStorage` upload paths need no change. `module/user_photo` and `tools/reset-databases/files` keep their own minio-go client. v1.139.0: five switches refuse a value they ignored before: `login_system` (an unknown `Storage`, `DefaultStorage` or device instance `Type`), a `tables` filter on an array-of-int64 column whose value is not a number or a list of numbers (`ARRAY_FILTER_VALUE_TYPE_NOT_SUPPORTED`, where every row was answered before), and a Redis `sentinel_addresses` that is not a string or a list of strings (`SENTINEL_ADDRESSES_WRONG_TYPE`; a `MustConnected` Redis exits the process); Oracle encrypted columns of `databases`, `databases/db`, `tables` and `databases/models` hold real ciphertext through the PL/SQL package `DXLIB_CRYPTO`; on SQL Server, key source `DbSessionCurrentSetting` of `databases/models` refuses a statement whose session setting is not set. In this module, the user list of `user_management` filters `organization_ids` as an array-of-int64 column: a request with `{"filter_key_values": {"organization_ids": "5"}}` now fails where it answered every user; send `5` or `[5]`. v1.140.0, Oracle only: `DXDatabaseTx.SelectWithEncryption` and `SelectOneWithEncryption` of `databases` return lower-case row keys (`row["name"]`, not `row["NAME"]`), and `InsertWithEncryption` and `UpdateWithEncryption` with RETURNING field names are refused (`ENCRYPTED_INSERT_RETURNING_NOT_SUPPORTED_ON_ORACLE`, `ENCRYPTED_UPDATE_RETURNING_NOT_SUPPORTED_ON_ORACLE`); this module calls none of the four. v1.141.0 adds `DXAPI.OuterMiddleware` (a handler put in front of the whole mux); left nil, as this module leaves it, nothing changes. | Services that also call dxlib directly: WebSocket code that passes gorilla/websocket types, direct callers of `db.Count`, `ModelDBTable.Delete`, `db.SQLExpression` and `db.Update`, code that updates a whole table on purpose, endpoints that declare a built-in security field as a parameter, reports that count `0`/`SYSTEM` as anonymous writes, Oracle users of salted hash columns or `CreateDatabase`, object storage clients, dashboards and alerts on `MINIO_*` errors or on the old object storage trace names, the removed IN-clause helpers, `databases/models`, Oracle users of encrypted columns, Redis configurations with `sentinel_addresses`, clients of the user list that filter `organization_ids` with a string, Oracle callers of the encrypted select, insert and update of `databases`. | Follow dxlib's MIGRATION.md from the pin the service had (v2.1.0 consumers: v1.135.0) to v1.141.0, one section at a time: v1.136.0, v1.137.0 (with its Oracle data steps, and README "Next release after v1.136.0" for the other behaviour changes), v1.138.0 (with its data steps for encrypted columns and MariaDB views), v1.139.0 (with its Oracle `DXLIB_CRYPTO` setup and data steps) and v1.140.0 (no data steps); v1.141.0 has no section. Check each Redis `sentinel_addresses` before the upgrade. Remove any built-in security field declared as an endpoint parameter before deploying. |
| v2.2.0 | The eleven announcement picture handlers of `module/general` (`AnnouncementPictureUpdate`, `...UpdateFileContentBase64[ByUid]`, `...DownloadSource[ByUid]`, `...DownloadSmall/Medium/Big[ByUid]`) read and replaced the picture of a soft-deleted announcement, and answered an absent one with `ROW_SHOULD_EXIST_BUT_NOT_FOUND` (BUG-030). | A deleted or absent announcement is answered 404 `RECORD_NOT_FOUND:<id or uid>`, as the announcement read answers it; nothing is read from or written to object storage. The stored files stay. | Services whose pages show or replace the pictures of deleted announcements (an archive view, a restore screen). | Restore the announcement first, or serve such pictures from an endpoint of the service's own. |
| v2.2.0 | On `main` before v2.2.0, the built-in field filter of the user, organization, profile (BUG-017) and webapp (BUG-028) edits matched exact lower-case names, so `IS_DELETED`, `UID`, `Created_At` and the like in `new` were written (BUG-031). `module/webapp` imported `user_management` and linked its dependencies (Firebase Admin SDK, gRPC). | Those names are dropped in any letter case. The filter is the new leaf package `module/rowfields` (`IsBuiltIn`, `Drop`); `user_management.IsBuiltInRowField` and `DropBuiltInRowFields` stay as wrappers. `module/webapp` no longer imports `user_management`. | Services whose clients send upper- or mixed-case field names in `new`; services that link `module/webapp` without `user_management` get a smaller binary. | Nothing; send field names in lower case. |
| v2.2.0 | On `main` before v2.2.0, `webapp` `AppEdit` and `PageEdit` (since BUG-028) answered 500, a recovered panic naming no parameter, to an edit without `new`, and looked up row 0 (not found) for an edit without the row id. | 400 `REQUEST_FIELD_VALUE_IS_NOT_EXIST:new` or `:id` when either is missing or null. | Clients of those edits, only on a request that was failing already. | Nothing. |
| v2.2.0 | On MariaDB, `form_number_management.Generate` never restarted a `RESET_PER_MONTH` counter: the first number of a month went on from the last month's sequence (BUG-029). | The first number of each month is 1, as on PostgreSQL. | Services that generate `RESET_PER_MONTH` form numbers on MariaDB. | Nothing; numbers already issued stay as they are. A month already started keeps counting from where it is until the next month. |
| v2.2.0 | `webapp` `AppEdit` and `PageEdit` wrote every field of `new` into the row, `id`, `uid`, `is_deleted`, `created_at`, `created_by_*` and `last_modified_by_*` included (BUG-028). | Those fields, and `last_modified_at`, `deleted_at` and `deleted_*`, are dropped from `new` before the write, and the names dropped are logged as a warning, as BUG-017 did for the user and organization edits. | Services that register the webapp edits with a passthrough `new`, or whose client sends the whole row back. | Nothing; soft-delete through the delete endpoints. |
| v2.2.0 | `webapp` `AppCreate`, `PageCreate` and `external_system` `ExternalSystemCreate` answered 500 (a recovered nil dereference) when a parameter they need was not declared or not sent, or had another type (BUG-027). | 400 `REQUEST_FIELD_VALUE_IS_NOT_EXIST:<name>`, or 400 naming the parameter of the wrong type. | Clients of those endpoints, only on a request that was failing already. | Nothing. |
| v2.2.0 | `lib.ImageObjectStorage.Update` wrote the source before decoding it, so a body with a valid header and corrupt pixels, an unconfigured processed-image storage or a scale that could not be encoded was refused with the stored source already replaced; an image much wider than tall failed at a processed width that rounds its height to 0 (BUG-026). | Every processed image is made before anything is written, and is at least one pixel high; a processed width of 0 or less is answered 500 `PROCESSED_IMAGE_WIDTH_NOT_POSITIVE` with nothing written. | Services that store images through `ImageObjectStorage`. | Nothing. |
| v2.2.0 | While `audit_log.DoError` wrote one error to error_log, it set dxlib's `log.OnError` to nil, so warnings and errors logged meanwhile by other goroutines reached no handler (no error_log row, no Telegram, no log file), and the swap was a data race (BUG-025). A failed error_log insert was logged to the console only. | `log.OnError` is left alone; every error reaches the handler chain. `DoError` does not re-enter itself from its own insert. A failed error_log insert (`AUDIT_LOG_INSERT_ERROR_LOG_FAILED`) and what dxlib logs while connecting for it now reach the other handlers too (Telegram, log file). Inserts no longer wait on one another, and no lock is held while the handler chain runs. While one goroutine makes the first connection to the error_log database, an error logged by another is not stored in error_log: `DoError` returns `AUDIT_LOG_ERROR_LOG_CONNECTING`, and the error still reaches the other handlers. | Services that set `log.OnError` to `audit_log.ModuleAuditLog.DoError`, alone or chained with `log.SetTelegramBot` or the file log. | Nothing; expect more of the errors that were lost before, and an alert when error_log cannot be written. |
| v2.2.0 | `tools/reset-databases` without `Config.Framework`: with no `storage` configuration, a database with no storage entry, a `database_type` that is not a string, or (in `Run`) `DisableRedisConnections` with no `redis` configuration or a `redis` entry that is not an object, the settings phase panicked (BUG-024). | It stops with an error naming the configuration and entry; `DisableRedisConnections` with no `redis` configuration does nothing, as `RunNoVault` already did. | Projects on the old `Config` path with one of those settings missing. | Nothing, or fix the setting the error names. |
| v2.2.0 | `audit_log.DoError` stored a message over 16000 bytes as its first 16000 bytes plus `...` (16003, possibly splitting a character), and put the cause's text in front of the message unsanitized; a NUL byte or invalid UTF-8 there made PostgreSQL refuse the error_log row (BUG-023). | The message is 16000 bytes at most, cut on a character boundary, `...` included; NUL and control bytes are written out as dxlib's log writes them (`0x00`) and invalid UTF-8 becomes U+FFFD, in the message, stack, location and URL. | Services that set `log.OnError` to `audit_log.ModuleAuditLog.DoError`. | Nothing. |
| v2.2.0 | On `main` before v2.2.0, in the `tools/reset-databases` framework: a migration holding `END`, `END WORK` or `END TRANSACTION` (PostgreSQL's `COMMIT`) was loaded, and committed the reset's transaction where it stood (BUG-022). | It is refused at load like `COMMIT`, naming the file. The `END` of a `CASE` expression or of a `BEGIN ATOMIC` routine body is not refused, nor is a column named `case` or `end` after `AS` or a dot. A `CASE` or `BEGIN ATOMIC` never closed in the file is refused too (`holds a CASE or BEGIN ATOMIC that is never closed`), since the statements after it cannot be checked. | Projects whose migrations hold a bare `END;`, or a CASE or BEGIN ATOMIC with no END (SQL PostgreSQL refuses too). | Take the `END` out: each migration runs inside the tool's transaction. Close the CASE or body. |
| v2.2.0 | `account_lockout` `GetLockoutStatus` reported `failed_attempts` 0 for a locked account (or only the attempts made after the lock), since the counter is reset when the lock is set (BUG-021). | It reports the count the account was locked with. | Services and admin screens that show the lockout status. | Nothing. |
| v2.2.0 | `passkey.DBStore.Add` could store more passkeys than `MaxPerUser` when adds of one user ran at once (BUG-004). | Adds of one user run one after another under a PostgreSQL advisory lock, so the limit holds. | Services on `passkey.DBStore`. | Nothing. A user already over the limit keeps those passkeys; further adds are refused with `ErrTooMany`. |
| v2.2.0 | A negative `OperationTimeout` in `session.Config`, `passkey.Config` or `user_photo.Config`, or a negative `user_photo.S3Config.Timeout`, was accepted, and the steps it bounds failed at once on an expired context, the fail-closed deletes included (BUG-020). | `session.NewValkeyStore`, `passkey.New`, `user_photo.New`, `user_photo.NewProfiles` and `NewS3Store` return an error naming the setting. | Services that set one of these to a negative value. | Set it to 0 (the default) or a positive duration. |
| v2.2.0 | With `FCMMessageMaxRetryDelayInSeconds` or `FCMTopicMessageMaxRetryDelayInSeconds` at 0 or less, the first failed FCM send panicked the drain goroutine and stopped the process (BUG-019). With a very large cap (`math.MaxInt64` seconds) and a max retry attempt count of 35 or more, a late retry panicked the same way or was scheduled at a meaningless time. | A cap of 0 or less retries the message on the next drain pass; a back-off never passes about 146 years, jitter included. | Services that set either variable to 0 or less, or to a very large value with a raised `FCMMessageMaxRetryAttemptCount` / `FCMTopicMessageMaxRetryAttemptCount`. | Nothing. |
| v2.2.0 | `OrganizationCreate`, `OrganizationCreateByUid` and `OrganizationCreateBulk` stored any parent the request named, one outside the caller's scope, deleted or absent included, or none; `OrganizationEdit` answered success to a `parent_id` null and changed nothing (dxlib drops a null from `new`) (BUG-018). | The parent must be the caller's own organization or a direct child, not deleted (every organization for a member of the root organization, id 1); any other is answered 404 `PARENT_ORGANIZATION_NOT_FOUND` and nothing is created. Only a member of the root organization may create an organization without a parent or send `parent_id` null in an edit; others get 400 `PARENT_ID_REQUIRED`. An edit that sends the row's own parent back unchanged (null for a row without one) is not checked, so a client echoing the row it read can edit the caller's own organization. A bulk upload checks every row's parent before it creates any, and errors name the row (`ORGANIZATION_PARENT_REFUSED_LINE_<n>`, `..._AT_ROW_<n>`, `INVALID_PARENT_ID_...`). These handlers need `organization_id` (int64) in `aepr.LocalData`. | Services where an administrator of a non-root organization created organizations outside its own and its children, or top-level ones. | Create those from a session of the root organization or of the parent; send `parent_id` (or `parent_uid`) on every create from a non-root session. |
| v2.2.0 | `OrganizationEdit`, `OrganizationEditByUidHandler`, `DoUserEdit` (behind `UserEdit`, `UserEditByUid`) and `SelfProfileEdit` wrote every field of `new` into the row, `id`, `uid`, `is_deleted`, `created_at`, `created_by_*` and `last_modified_by_*` included (BUG-017). | Those fields, and `last_modified_at`, `deleted_at` and `deleted_*`, are dropped from `new` before the write, and the names dropped are logged as a warning. `user_management.DropBuiltInRowFields` and `IsBuiltInRowField` are new exports. | A service whose `new` is a passthrough object or declares one of these fields, or whose client sends the whole row back as `new`. | Nothing; soft-delete and restore through the delete and undelete endpoints. A later dxlib refuses such a declaration at registration: remove it from the endpoint. |
| v2.2.0 | Organization edit by uid accepted a `parent_uid` that was the organization itself or one of its descendants; edit by id passed `parent_id` on unchecked, and edit by uid passed a `parent_id` sent in `new` on unchecked; a deleted organization could be named as parent by uid (BUG-016). | Both edits answer 400 `CIRCULAR_REFERENCE` for such a parent, and 404 `PARENT_ORGANIZATION_NOT_FOUND` for a parent that is absent, deleted or outside the caller's scope. | Services that re-parent organizations. | Nothing, unless a client relied on one of these edits; a tree that already loops is reported as `ORGANIZATION_PARENT_CHAIN_LOOPS_AT:<id>` and must be repaired in the database. |
| v2.2.0 | `OrganizationRead`, `OrganizationReadByUid`, `OrganizationReadByName`, `OrganizationEdit`, `OrganizationEditByUidHandler` and `OrganizationDelete` served any organization to any caller (BUG-015). | A caller whose session organization is not the root (id 1) reaches only its own organization and its direct children, the rows `OrganizationSearchPaging` already lists; any other is answered 404 `RECORD_NOT_FOUND`, as if absent. These handlers need `organization_id` (int64) in `aepr.LocalData`, as the search does. | Services where an administrator of a non-root organization managed a sibling, a parent or a grandchild. | Manage those from a session of the root organization or of the parent; set `organization_id` in `LocalData` where a custom middleware does not. |
| v2.2.0 | `UserSuspend`, `UserActivate` and `UserUndelete` ignored an error reading the `id` parameter. | The error is returned. | None in practice; dxlib checks parameters first. | Nothing. |
| v2.2.0 | `SelfLoginCaptchaV3` panicked when the request carried no pre-key data (BUG-013); `GetOrInitUserPrivilegeVersion` panicked without a session store (BUG-012); a stored password hash with an empty method element panicked the login (BUG-011). | Each answers an error naming what is missing (`SelfLoginCaptchaV3:PRE_KEY_DATA_NOT_IN_ENCRYPTION_PARAMETERS:<type>`, `passwordHashVerify:INVALID_HASH_METHOD_ELEMENT_LENGTH_<n>`); the privilege version is 0 without a session store. | None that worked before. | Nothing. |
| v2.2.0 | A login that rehashed a password stored with an older method rewrote every `user_password` row of the user, so the history held the current password and a change racing the login could get the old password back (BUG-010). | Only the row verified is rehashed. | Services whose `CurrentPasswordHashMethod` is newer than some stored hashes. | Nothing. Rows rewritten before this release keep the hash written then; this release does not restore them. |
| v2.2.0 | On `main` before v2.2.0, in the `tools/reset-databases` framework: with `sslmode` `require`, `verify-full` or `prefer`, a TCP host was reached in plaintext (BUG-005); a row committed while the reset waited for its locks was missed by the recheck and cleared (BUG-006); extensions in a dropped schema were not in the plan (BUG-007); a refused or rolled back reset could leave a new marker (BUG-008); a split-chain report that could not be written put its SQL in the warning and the audit (BUG-009). | TLS follows `sslmode` for the TCP host, and the address wins over host and port in the options; the reset transactions are read committed, so the recheck sees such a row and stops; each extension the reset drops is named in the plan and its IRREVERSIBLE line and is part of the fingerprint; a database's first marker is written inside its reset transaction after the recheck, the other stores' once the databases commit; an unwritable report is printed in the run's output only, and the warning and audit carry its path and the error. | Users of `Config.Framework`. | Make the migrations recreate any extension the plan names (`CREATE EXTENSION IF NOT EXISTS ...`); a server without TLS now refuses `require` and `verify-full`, as it should. |
| v2.2.0 | `module/session` had no per-tab token or client binding. | All opt-in, and a zero `Config` keeps the earlier keys, behaviour and Valkey ACL. With `TabTokenHeader` set, `Create` and the new `Resume` issue `Session.TabToken`, and `Check` refuses a cookie and tab token of different sessions with `ErrTabTokenMismatch`, audited as `session_violation`, sent to `Config.Alarm`, and blocks the user account for `BlockDuration` (15 minutes) by default (`ErrBlocked` until then; `Unblock` lifts it). `DisableUserAccountBlock` turns the account block off; the client address block stays opt-in (`BlockClientAddress`), since many people often share one address. Logout, expiry, re-login, rotation, retired tabs and sessions older than the switch answer `ErrStaleTab` and block nothing. `EndOnClientAddressChange` and `EndOnUserAgentChange` end a session used from another address or User-Agent (`ErrSessionEnded`). | Services that set `TabTokenHeader`. | Keep the tab token in the page's memory and send it in that header; set `DisableUserAccountBlock` if an account block is not wanted; call `Unblock` from support tooling. |
| v2.2.0 | No device enrolment; no general warning type. | New `module/device`: native app installs enrolled with a device key and optional App Attest or Play Integrity attestation, verified by a one-time code or an approval, with access and refresh tokens that each need a fresh proof signed by the device key. One-time code attempts count per device across new codes: at the limit no new code is sent (`ErrAttemptsExhausted`) until the code TTL after the last wrong answer has passed. A device revoked while tokens are being issued gets none. New `auth_audit.Warning` and `Alarm`. `github.com/fxamacker/cbor/v2` becomes a direct dependency. | Services that adopt `module/device`. | Nothing for others. |
| v2.2.0 | `tools/reset-databases` ran the old `Config` only. | The reset framework, opt-in through `Config.Framework` (nil keeps the old behaviour; `Run` and `RunNoVault` keep their signatures). With it, the environment comes from `Framework.Environment` or `<PREFIX>_ENVIRONMENT`, and an unknown or missing name counts as production; `IS_DEV` and `RESET_*` are ignored with a note; one rules table per environment; markers in every store; a plan before the confirmation; migrations up and down with a report on a split chain; seed files checked by sha256. | Projects that move a reset tool to the framework. | Follow "Moving an existing tool to the framework" in [tools/reset-databases/README.md](tools/reset-databases/README.md); set the environment on every target. |
| v2.2.0 | dxlib v1.135.0 required `github.com/gorilla/websocket` v1.5.3 (GO-2026-6278). | dxlib v1.136.0 carries its own WebSocket code with mask keys from `crypto/rand`; gorilla/websocket leaves the module graph. | Consumers that used gorilla/websocket only through this module. | Require it in the consumer's own `go.mod` if its code imports it. |

## Permission table

`module/permission_table` prints the grants the module's permission check reads, as the permission table
SpecArch's `extract permissions` reads (format version 1). A service calls it once its databases are open,
for example behind a flag that prints and exits:

    err := permission_table.Print(ctx, &log.Log, os.Stdout)

It prints one JSON object, its first line `{` alone, with `grants` (each role and privilege it grants, by
name id, read from `user_management.role_privilege` as `self.DxmSelf.RegenerateSessionObject` reads it, without
the deleted roles) and `gates` (each check that runs only when a setting is present, and so lets every request
through while the setting is empty). Both lists are sorted, each entry listed once. `EVERYTHING` is printed as stored, not
expanded. The module's own middleware has no gate (`ModuleGates` says why); a service passes the gates of its
own middleware after the writer, as `permission_table.Gate{Check: ..., Setting: ...}`. SpecArch's
`tools/permissions/dump-permissions.sh` runs the service's printing command in a committed folder and adds the
format version, the folder's path and the commit.
dxlib's log writes to standard output and the dump script wants `{` alone on the first line, so keep every log
line off standard output while printing: write the table to a file and print that file afterwards.

## Tables of user management (`module/user_management`)

[docs/user-management.md](docs/user-management.md) is the standard for a service that takes its users, roles, privileges and
menu from this module: the design, and the steps to start a service or to move one. This section and the next two have the
details.

The database schema `user_management` has the same tables, names and columns in every service. A service never adds,
renames or removes a table or a column there; it makes its own tables in a schema of its own.
`DxmUserManagement.PostgreSQLSchema()` gives the SQL text that makes the schema on PostgreSQL 13 or later: 18 tables
and 11 views. `Init` does not run it. The service does, in one transaction:

    um := &user_management.ModuleUserManagement
    um.UserOrganizationMembershipType = user_management.UserOrganizationMembershipTypeSingleOrganizationPerUser // default: MULTIPLE
    um.Init(databaseNameId, passwordKeyDef) // nil for a service without passwords
    text, err := um.PostgreSQLSchema()

The text can run again: it changes no row, and to a table that exists it adds only the column `ip_address_web_app` of
`user_session_detail` when that is not there. It fails, and changes nothing, when two menu items
that are not deleted have the same `nameid` (see "Menu"). It makes no rows. Make the root organization first,
so that it gets the id 1: its members reach every organization.

Each view has a row for a deleted row of its table too. In `v_user`, the lists of organizations and roles and the columns
`organization_name`, `organization_type` and `membership_number` skip a deleted membership and a deleted organization or
role. The lists of roles in `v_organization` skip a deleted link and a deleted role.

Two settings change the text, and no table or column name:

- **Password key** (`UserPasswordEncryptionKeyDef`): `v_user_password` decrypts with its `SessionKey`, and the text
  makes the extension `pgcrypto`. `value` is NULL for a reader that has not set the key. Without a key definition, the
  text needs no extension and `user_password` stays empty. A user without a password row is correct in both cases.
- **Organizations for each user** (`UserOrganizationMembershipType`): the unique keys of the two membership tables.

| Table | `SINGLE_ORGANIZATION_PER_USER` | `MULTIPLE_ORGANIZATION_PER_USER` or empty |
| --- | --- | --- |
| `user_organization_membership` | `user_id` | `user_id, organization_id` |
| `user_role_membership` | `user_id, role_id` | `user_id, organization_id, role_id` |

**From SINGLE to MULTIPLE on a database that exists**: running the text again is not enough, because it leaves the two
old unique indexes in place and they still hold a user to one organization. Remove them in the same change step:

    DROP INDEX user_management.user_organization_membership_single_key;
    DROP INDEX user_management.user_role_membership_single_key;

What the database refuses:

- **Links**: a row that names a user, role, privilege, organization, parent, menu item or identity provider that does
  not exist. A row marked as deleted still exists. So a row that others point to cannot be removed completely; mark it
  as deleted, as this module does.
- **States**: a `status` of a user or an organization other than `ACTIVE`, `SUSPENDED` and `DELETED`.
- **Names that are taken**: `loginid` and `identity_number` of a user, `nameid` and `name` of a role, `nameid` of a
  privilege, `code` and `name` of an organization, `nameid` and `issuer_address` of an identity provider. A deleted row
  keeps its names. An empty identity number may repeat.
- **A second menu item with the same `nameid`**. A deleted item does not count here, so its `nameid` is free again.
- **A second live link**: the two membership tables, `organization_role`, `role_privilege` and `user_identity`. Deleted
  rows do not count here, so what was taken away can be given again.

Three things it does not check: the channel type and category of a message (the module writes channel type 1 also when
those tables are empty), `loginid_sync_to` (the handlers answer 400), and `user_photo`, below.

Two tables are for the sign-in with a provider:

- `user_identity_provider`: a service outside this one that signs users in: its `issuer_address`, and the names of the
  claims that hold the user and the organization. Never put a secret in it.
- `user_identity`: which user a person at a provider is. `module/oidc_sign_in` reads both tables and adds the first link;
  an administrator adds and removes a link with the handlers of "Users who sign in with a provider".

Three of the tables are not used by `Init`:

- `user_photo`: the table of `module/user_photo`; pass `"user_management.user_photo"` to its `NewDBStore`. `user_uuid` is
  the `uid` of the user, but without a foreign key, because the types differ.
- `user_photo_file`: the photos, for a service that keeps them in the database. No store uses it yet.
- `user_session_detail`: one row for each sign-in. `session_id` is the SHA-256 checksum of the token, as
  `session.SessionID` gives it. Never store the token. `client_address` is the address of the browser, and
  `ip_address_web_app`, which may be empty, the address of the web application that made the call for the browser: at most
  50 characters.

**A sign-in must never use a deleted row of `user_identity_provider` or `user_identity`**: read both with
`is_deleted = false`, or a link that was removed still signs the person in. `module/oidc_sign_in` does. Nothing in this
module writes `user_identity_provider`, `user_photo_file` or `user_session_detail` yet, and nothing removes session rows
past `expires_at`; the service does.

## Rules for giving and taking roles (`module/user_management`)

Two rules are off until a service sets them, before it answers requests:

    um := &user_management.ModuleUserManagement
    um.CallerMustHoldGivenPrivileges = true
    um.ProtectedRoleNameIds = []string{"ADMINISTRATOR"}

**`CallerMustHoldGivenPrivileges`**: a caller cannot give a right that the caller does not have.

- It covers a role for a user (`UserRoleMembershipCreate`), the role of a new user (`UserCreate`, `UserCreateV2`,
  `UserCreateWithoutPassword`, `UserCreateBulk`), the roles of a user who comes back (`UserUndelete`), the roles of a user
  who gets a sign-in link (`UserIdentityCreate`) and a privilege for a role (`RolePrivilegeCreate`). The answer is 403
  `PRIVILEGE_NOT_HELD_BY_CALLER` and names the missing privileges.
- The rights of the caller are read from the database in the transaction of the write, not from the session: the
  privileges of all roles of the user in every organization, without the deleted roles. A caller who is not active, or a
  request without `user_id` in `LocalData`, has none.
- `EVERYTHING` counts as each privilege. Only a caller who has it can give it.
- `UserCreateBulk` stops at the refused line. The users of the lines before it stay. A line without a `role_id` is refused
  too, with 422 `ROLE_ID_MISSING`, also when this rule is off.
- Not covered: the `RolePrivilege...Insert` functions, which a service calls at its start without a caller, and
  `UserActivate`, after which a suspended user has the earlier roles again.

**`ProtectedRoleNameIds`**: at least one active user of the service keeps each of these roles.

- 409 `LAST_PROTECTED_ROLE_HOLDER` is the answer of `UserRoleMembershipSoftDelete`, `UserRoleMembershipHardDelete`,
  `UserSuspend`, `UserDelete`, `UserDeleteByUid`, and of `UserEdit` and `UserEditByUid` with a status other than `ACTIVE`,
  when no active user would have the role after it. `RoleDelete` and `RoleDeleteByUid` give it when any active user has
  the role.
- All organizations count together. A role can lose its last user in one organization while a user in another one has it.
- `RoleEdit` and `RoleEditByUid` answer 409 `PROTECTED_ROLE_NAMEID` to a change of the nameid.
- The handlers lock the rows of the protected roles, so that two requests at the same time cannot take the last two users.
- A nameid without a role protects nothing; each check then logs a warning.
- Not covered: the suspension or deletion of an organization.

Each refusal is a warning in the log, with the caller, the target and the role. A service that writes these tables itself,
or calls the functions of a table such as `Role.RequestSoftDelete`, goes around both rules.

## Users who sign in with a provider (`module/user_management`)

Three handlers for the administrators of a service whose users sign in with `module/oidc_sign_in`:

| Handler | Parameters | What it does |
| --- | --- | --- |
| `UserCreateWithoutPassword` | those of `UserCreateV2`, without `password` | Makes a user and stores no password. The first sign-in with the same verified email address then makes the link. |
| `UserIdentityCreate` | `user_id`, `provider`, `provider_user_id`, and as an option `provider_organization` | Links the user to an account at the provider. |
| `UserIdentitySoftDelete` | `user_id`, `provider` | Removes the link of the user at the provider. |

`provider` is the `nameid` of the provider. `provider_user_id` is the value of the claim `user_claim_name`: `sub` for Google,
and `oid` for Microsoft 365, a UUID in small letters. It is not the email address.

- **Give each endpoint a privilege** and the check of `module/self`. A link gives all rights of the user to the owner of the
  linked account. With `CallerMustHoldGivenPrivileges`, `UserIdentityCreate` answers 403 when the user has a privilege that
  the caller does not have, also when the user is suspended. To remove a link takes only the privilege of the endpoint.
- **Check the email address** before you make a user without a password: whoever has the mailbox gets the account.
- **`OnUserAfterCreate` gets an empty password** from `UserCreateWithoutPassword`, and `OnUserFormatPasswordValidation` does
  not run. `UserResetPassword` gives the user a password later.
- **One link for a user at a provider, and one user for an account.** `UserIdentityCreate` answers 409
  `USER_IDENTITY_ALREADY_EXISTS` or `IDENTITY_LINKED_TO_ANOTHER_USER` to a second one. A user, a provider or a link that is
  not there is answered 404.
- **A removed link does not come back by email.** The row stays, marked as deleted, and stops the link by email for this user
  and this account. Only `UserIdentityCreate` adds it again, as a new row. Never erase the row: that takes the protection
  away.
- **A removed link ends no session.** The user stays signed in until the session ends. To end it now, call `RevokeAll` of the
  `session.Store` with the `uid` of the user after the handler.
- `UserCreateBulk` gives each user a random password, so a user from a file gets a link from an administrator.
- Adding and removing a link need PostgreSQL. The database role that runs them needs SELECT, INSERT and UPDATE on
  `user_identity`, and SELECT on `user_identity_provider`. The role of `DBStore` in `module/oidc_sign_in` needs no UPDATE.

## Menu (`module/user_management`)

The menu is one tree in the table `menu_item`. A session has the items that its user can see in `menu_tree_root`. An item
shows when the user has its privilege, or when an item below it shows. An item without a privilege is a group: it shows
only for the items below it. The menu is no protection: each endpoint checks the privilege itself.

**Apps.** There is no column for an app. Put the name of the app in front of the `nameid` of each privilege, for example
`app-a.job.create`. A user whose roles have only privileges of `app-a` then sees no item of `app-b`. A user with
`EVERYTHING` sees all apps. An item for all apps names a privilege without an app name.

**At the start of a service**, `MenuSynchronize` writes the list of the service:

    notInList, err := um.MenuSynchronize(ctx, &log.Log, user_management.MenuDefinition{
        Privileges: []user_management.PrivilegeDefinition{
            {NameId: "app-a.job.read", Name: "Read jobs"},
        },
        Items: []user_management.MenuItemDefinition{
            {NameId: "app-a.jobs", Name: "Jobs", Items: []user_management.MenuItemDefinition{
                {NameId: "app-a.jobs.list", Name: "All jobs", PrivilegeNameId: "app-a.job.read"},
            }},
        },
        NameIdPrefix: "app-a.",
    })

- It writes what is missing or different, in one transaction. When nothing differs, it writes nothing. Two instances can
  start at the same time.
- The list wins. A listed item that a user changed, moved or deleted is again as in the list after the next start. A
  deleted one comes back as a new row with another `id` and `uid`. The name and the description of a listed privilege
  follow the list too.
- An item without `ItemIndex` gets its position in the list, from 1.
- It deletes nothing and gives no privilege to a role. `notInList` has the menu items and the privileges that are in the
  database and not in the list. `NameIdPrefix` limits only this report; set it when more than one app has a menu in the
  database.
- It returns an error that names each fault, and writes nothing, when the list has an empty or double `nameid`, an empty
  name or a `/` in the `nameid` of an item, when an item names a privilege that is not there, when the database has a
  listed item two times, or when a listed privilege is marked as deleted. Such a privilege would give its rights back to
  the roles that had it.

**For a menu page**, these are handlers. `MenuItemEdit`, `MenuItemMove` and `MenuItemDelete` take the parameter `id`; the
same names with `ByUid` take `uid`.

| Handler | Parameters | Answer |
| --- | --- | --- |
| `MenuItemCreate` | `nameid`, `name`; as an option `parent_id` or `parent_uid`, `privilege_id` or `privilege_uid`, `item_index` | the `uid` |
| `MenuItemEdit` | `new` with `name`, `privilege_id` or `privilege_uid` (null: no privilege), `item_index` | the saved item |
| `MenuItemMove` | `new` with `parent_id` or `parent_uid` (null: the top level), as an option `item_index` | the saved item |
| `MenuItemDelete` | none more | empty; the item is marked as deleted |
| `MenuItemList` | none | all items that are not deleted, in the order of the menu, for any caller |

| Refused | Answer |
| --- | --- |
| A parent that is deleted or does not exist | 422 `PARENT_MENU_ITEM_NOT_FOUND` |
| A privilege that is deleted or does not exist | 422 `PRIVILEGE_NOT_FOUND` |
| A `nameid` that another item has | 409 `MENU_ITEM_NAMEID_EXISTS` |
| The delete of an item that has items below it | 409 `MENU_ITEM_HAS_CHILDREN` |
| A move below the item itself or below an item under it | 400 `CIRCULAR_REFERENCE` |
| Another `nameid` or another parent in an edit | 400 `MENU_ITEM_NAMEID_FIXED`, `MENU_ITEM_PARENT_FIXED` |
| An empty `nameid` or name, or a `/` in the `nameid` | 400 `NAMEID_MISSING`, `NAME_MISSING`, `INVALID_NAMEID` |
| An item that is deleted or does not exist | 404 `RECORD_NOT_FOUND` |

`composite_nameid` is the path of `nameid`s with `/` between them, and `level` the number of items above the item. The
functions above write both, also for the items below one that moves.

**Live sessions** show a change of the menu after their next reload: when the rights of the user change, or at a new
sign-in. A change of the menu alone makes no session reload.

These functions need PostgreSQL, except `MenuItemList`. A service that writes `menu_item` itself, or calls
`MenuItem.RequestSoftDelete`, goes around the checks. This query finds the double `nameid`s that stop the text of
`PostgreSQLSchema()`:

    SELECT nameid, count(*) FROM user_management.menu_item WHERE NOT is_deleted GROUP BY nameid HAVING count(*) > 1;

## Names a service sets for itself

- `module/account_lockout` starts every Redis key with `core.redis_key_prefix` from the `account_lockout`
  configuration (`AccountLockoutConfig.RedisKeyPrefix`); unset, it is `dxlib:account_lockout`. A service that
  already has lockout keys in Redis sets its old prefix before it upgrades, or its stored lockouts and counters
  are no longer read.
- `module/push_notification` names the tracer of its FCM spans `push_notification.TracerName`, by default the
  package's import path. A service whose dashboards read another tracer name sets it at start-up.
- `module/push_notification` reads each FCM application's service account from its row (`RAW`, `FILE`, `ENV`,
  `VAULT`) unless the service sets `FCM.ServiceAccountResolver`. The resolver gets the
  `push_notification.fcm_application` row and returns the service account JSON and a credential version (a secret
  store's version, a hash: any text that changes with the credential), on every drain pass. A new version
  replaces the cached Firebase client, so a rotated service account is used without a restart. A resolver error,
  no service account or an empty version holds that application's messages (not sent, not counted as an attempt)
  and logs the application and the cause. `FCM.ClientOptions` are added to every Firebase client the drain builds,
  for example `option.WithEndpoint(url)` to send to a test server.
- `tools/reset-databases` reads `VAULT_PATH` with the default `kv/data/dev`.

## Endpoint rate limit and trusted proxies (`module/self`)

`DxmSelf.MiddlewareRequestRateLimitCheck` limits each endpoint that has a rate-limit group per client address,
through dxlib's `endpoint_rate_limiter`. The client address is chosen by `rateLimitClientKey` in
`module/self/rate_limit_key.go`:

- It is the TCP peer's address (`http.Request.RemoteAddr`) without its port. IPv4-mapped IPv6 is written as IPv4,
  and an IPv6 zone is dropped.
- `X-Forwarded-For` is read only from the transport header (every line of it), never from the header inside an
  end-to-end encrypted payload, and only when the TCP peer is a trusted proxy. The key is then the right-most
  address of the header that is not a trusted proxy, so entries a client wrote in front of the proxy's are ignored.
- With an empty list, from a peer that is not trusted, or when every entry is trusted or an entry is not an IP
  address, the key is the TCP peer, and a warning (`RATE_LIMIT_FORWARDED_FOR_*`) names the setting and what to do.
  It is logged at most once per peer address and hour, and carries at most 200 characters of the header, quoted.

The setting is `trusted_proxies` in the `rate_limit` object of the `system` configuration (the one that holds
`sessions`), `system.rate_limit.trusted_proxies` (`self.RateLimitTrustedProxiesSetting`). It is a list of IP
addresses and CIDR ranges; one string with entries split by commas or spaces is accepted too:

    "rate_limit": {
      "trusted_proxies": ["10.0.0.5", "10.1.0.0/16", "fd00::/8"]
    }

- **The default is an empty list**: the header is never read.
- **A deployment behind a reverse proxy or load balancer MUST set it** to the addresses the proxy connects from, or
  every user shares one bucket, the proxy's address. List only proxies that append the client's address to
  `X-Forwarded-For` (most do by default), and every proxy in the chain.
- An entry that is neither an address nor a range refuses each rate-limited request with 500
  `RATE_LIMIT_TRUSTED_PROXIES_INVALID`, naming the entry in the log, rather than dropping it.
  `self.ParseRateLimitTrustedProxies` checks a list at start-up.
- The setting is read on each request, so a change to the configuration data takes effect at once.

## Maintenance mode when the global store fails (`module/self`)

The mode of the system is one value in the global store (`GlobalStoreRedis`). The middleware reads it at each request of a
signed-in user, and the sign-in handlers read it at each sign-in. A mode that is not set is the normal mode. When the store
does not answer, the mode is not known:

- By default the request goes on as in the normal mode, also during maintenance. The log has a warning
  `SYSTEM_MODE_UNKNOWN` with the cause, at most once a minute.
- With `RefuseWhenSystemModeUnknown = true` in `DxmSelf`, the answer is 503 `SYSTEM_MODE_UNKNOWN`, also for a user with the
  privilege to set the mode. Set it only in a service whose global store is connected: without the store, no signed-in user
  gets through.

`SystemModeIsMaintenance` returns only a bool, so it is false when the store does not answer, also with the setting. It has
a warning of its own, also at most once a minute.

## Sessions in Valkey (`module/session`, `module/credentials`, `module/auth_audit`)

The base of a login framework: a session store in Valkey that carries the user's profile, with every change
to the user written into all of that user's sessions at once.

- **Cookie**: a 256-bit random token, base64url (43 characters), in a `__Host-` cookie (default
  `__Host-session`) with `Path=/`, `Secure`, `HttpOnly`, `SameSite=Strict` and no `Domain`
  (`Config.Cookie`, `Config.ClearCookie`, `Config.TokenFromRequest`). A value of any other form is refused
  before Valkey is asked.
- **Keys**: the session is a hash at `<KeyPrefix>s:<hex SHA-256 of the token>`, never the token itself; it
  holds the user uuid, auth method, CSRF token, creation time, absolute expiry and the profile (username,
  display name, status, photo reference and version, roles, permissions) with its version. Every session of
  a user is listed in the set `<KeyPrefix>u:<user uuid>`, and `<KeyPrefix>v:<user uuid>` keeps the highest
  profile version propagated for the user. The service sets `KeyPrefix`.
- **Expiry**: a sliding idle TTL (`IdleTTL`, default 15 minutes) that never runs past the absolute expiry
  (`AbsoluteTTL`, default 12 hours), both as Valkey TTLs. Times come from Valkey's own clock.
- **Rotation**: `Rotate` gives a session a new token and CSRF token at a privilege change, keeping its creation
  time and absolute expiry; `Logout`, `RevokeSession` (one of the caller's own sessions, by id; another user's
  id answers `ErrNotFound`, as a missing one does) and `RevokeAll` (every session of a user, for disable and
  delete) end sessions.
- **Propagation**: after the database commit of a change to a user (display name, status, photo, roles), the
  service calls `PropagateProfile`; one Lua script writes the profile into every session of the user. A copy
  with a lower `Profile.Version` never replaces a higher one, also for a login, rotation or rebuild that read the
  profile just before the change: such a login takes the current profile from the `ProfileLoader`, or is refused
  when there is none. When the write fails, every session of the user
  is deleted (fail closed), the cause logged and audited, and a `*PropagationError` returned; when even the
  delete fails (Valkey down), the error says so and carries both causes, and the service should retry
  `RevokeAll` once Valkey is back. The database stays the authority: `InvalidateProfiles` drops the cached
  copies and the next `Get` of each session rebuilds it through the service's `ProfileLoader`.
- **Audit**: every login, refused login, logout, rotation, revocation and propagation goes to an
  `auth_audit.Sink` the service points at its own append-only store. A login whose audit record cannot be
  written is refused and its session deleted; so is a rotation (its old token is already gone). `auth_audit/pgsink`
  writes to an append-only PostgreSQL table (below); `auth_audit.Memory` is for tests.
- **Credentials**: the store connects through `credentials.RedisConnection`, a dxlib redis connection made
  with the credential a `credentials.Provider` returns, never with configuration values or the environment.
  It reconnects with the provider's newer credential when the current one is within `RenewBefore` of its
  expiry, when Valkey refuses it (`WRONGPASS`, `NOAUTH`), or on `Refresh`; the sessions stay in Valkey across
  it. Calls refused at the same moment reconnect once between them, and a credential the provider still returns
  after Valkey refused it is not tried again. Each new credential is first tried on one connection, with the
  same TLS settings as the real one, that is closed afterwards, and only an accepted one goes to dxlib's
  `Connect` (a failed `Connect` leaves its client running); after a failed attempt the next waits `RetryMin`
  (1 s), doubling up to `RetryMax` (30 s), and calls in between get the last error at once. Its methods
  (`Eval`, `HGet`, `Command`) and the store's `Connection` interface take and return plain Go values, so no
  Redis client type is part of the API.
  `credentials.Fixed` is for tests only.

Valkey:

- dxlib's redis package pins `github.com/go-redis/redis/v8` v8.11.5, which speaks RESP2 and authenticates with
  `AUTH <user> <password>`; Valkey accepts both. The tests run against `valkey/valkey:9.1.3`.
- One node or a Sentinel-managed primary. Valkey Cluster is not supported: the scripts reach sessions through the
  per-user set.
- TLS is off (plain TCP) unless the connection is given TLS settings, either a `*tls.Config` in
  `RedisConnection.TLSConfig` or a tls block through `SetTLSFromBlock`, in dxlib's client vocabulary (the keys
  of the `tls` block of a dxlib redis configuration):

      conn := credentials.NewRedisConnection("sessions", "valkey.internal:6380", 0, "valkey/sessions", provider)
      err := conn.SetTLSFromBlock(utils.JSON{
          "tls-policy":  "intermediate",
          "ca-trust":    "custom",                        // or "system" for the system roots
          "ca-files":    []any{"/etc/valkey-tls/ca.crt"},
          "cert-file":   "/etc/valkey-tls/client.crt",    // optional: a client certificate
          "key-file":    "/etc/valkey-tls/client.key",
          "server-name": "valkey.internal",               // optional: when the address's host is not on the certificate
      })

  The files are read by `SetTLSFromBlock`, so a missing one is an error there. TLS 1.2 is the floor. The trial
  connection and the real one use the very same `tls.Config`, so a credential is never accepted over a path the
  real connection does not take. A failed handshake is reported with its class (`TRUST`, `NAME`,
  `VALIDITY_WINDOW`, ...), the TLS settings and what to check. Without TLS, keep Valkey on a private network.
- Run Valkey with `maxmemory-policy noeviction`, so sessions are never dropped silently.
- An ACL user limited to the prefix is enough:

      ACL SETUSER <user> on ><password> resetkeys ~<KeyPrefix>* resetchannels -@all +ping +select +eval +evalsha
        +script|load +time +hset +hget +hmget +hdel +del +exists +pexpire +pttl +sadd +srem +smembers

The tests that need Valkey start a throwaway container and make such an ACL user for each test:

    tools/test-valkey.sh -v             # PODMAN=... names the container command (default podman)

The container listens on plain TCP and on a TLS-only port that requires a client certificate; the script makes a
one-day CA, a server certificate for `valkey.test` and a client certificate with `openssl`. The TLS tests run the
session store and `RedisConnection` with a prefix-limited user over it, and check that a wrong CA, a missing client
certificate, a missing server name or plain TCP all fail at the trial connection. Without
`DXLIB_MODULE_TEST_VALKEY` (and `DXLIB_MODULE_TEST_VALKEY_TLS` for the TLS tests) set, `go test ./...` skips them.

### Per-tab header token, mismatch block and client binding (v2.2.0)

Every rule below is off in a zero `Config`, so a service that sets none of the new fields keeps today's behaviour,
keys and ACL. Setting `TabTokenHeader` turns on the tab tokens and, with them, the account block on a mismatch. They need no new Valkey command: the ACL above stays as it is.

- **Tab tokens** (`Config.TabTokenHeader`, for example `X-Session-Token`): `Create` returns, besides the cookie, a
  random 256-bit token for the tab that logged in (`Session.TabToken`), and `Resume` issues one more from the cookie
  alone, for a page that was loaded or reloaded (the page lost its in-memory token). The page keeps the token in
  memory only, never in storage or a cookie, and sends it in that header. `Check(ctx, cfg.RequestFrom(r, addr))`
  accepts a request only when its cookie and its header token belong to the same live session, and slides the
  idle TTL. Each tab holds its own; a session keeps at most `MaxTabsPerSession` (default 64), and past it the
  least recently used one is retired. Valkey keeps only SHA-256 hashes: a JSON list in the session hash (field
  `tt`) and an index key `<KeyPrefix>h:<hash>` per token (session id, user, and a retired mark once its session
  ends), living for the session's absolute lifetime so a token of an ended session is told apart from one never
  issued. `Rotate` moves every tab to the new session.
- **Mismatch** (refused with `ErrTabTokenMismatch`, written to the audit Sink as `session_violation`, and sent to
  `Config.Alarm` as an `auth_audit.Warning`): a live session's cookie with no tab token
  (`tab_token_missing`), with one this store never issued (`tab_token_unknown`) or with another user's live
  session's token (`tab_token_other_session`), and the reverse, a live session's tab token without its cookie
  (`session_cookie_missing`). The account involved is then blocked for `BlockDuration` (default 15 minutes):
  `Check`, `Resume` and `Create` refuse it with `ErrBlocked` until it runs out or `Unblock` lifts it.
  `DisableUserAccountBlock` turns the account block off (a mismatch is then refused and reported only).
  `BlockClientAddress` (off by default) blocks the client address too, for the same time. Turn it on only where
  clients do not share addresses: one address is often shared by many people (an office behind one NAT, a mobile
  carrier's gateway), and one stale or forged request there would lock all of them out for 15 minutes. Blocks live in Valkey
  (`<KeyPrefix>ba:<SHA-256 of the address>`, `<KeyPrefix>bu:<user uuid>`).
- **Not a mismatch** (`ErrStaleTab`, nothing blocked or reported; the page reloads and resumes): a tab token of a
  session that ended (logout, expiry, a binding rule) or that was retired, one of another live session of the same
  user (a second login in the same browser), a request that left a tab with the cookie of a session rotated in the
  last minute, and a session that started before tab tokens were turned on. An unknown or malformed cookie alone
  is `ErrNotFound`/`ErrInvalidToken`, never a block, so stray traffic blocks nobody.
- **Client binding** (`EndOnClientAddressChange`, `EndOnUserAgentChange`): `Create` keeps the SHA-256 of the
  login's client address and User-Agent in the session; a `Check` or `Resume` from another address or with another
  User-Agent ends the session (`ErrSessionEnded`), audited as `session_ended` and sent to the Alarm. Off, they go
  to the audit record only, as before.
- **Limits**: `IdleTTL` and `AbsoluteTTL` stay as they are (for example 30 minutes and 12 hours). Every sign-in
  issues a new cookie token, CSRF token and tab token; a cookie planted before sign-in is never adopted.
- **The CSRF token**: a request that carries the tab token in a custom header is already one a cross-site page
  cannot send (a custom header needs a CORS preflight, and the token is not readable from another origin), so with
  tab tokens on `CheckCSRF` is optional; it stays for services that use it, and both may be checked.
- **What a tab token does and does not stop**: it stops cross-site requests, a tab of an ended session, and a
  token copied between sessions or users. `Resume` mints one from the cookie alone, so a stolen cookie can mint
  one too: against cookie theft, turn on the client binding. Make `Resume` the first call of every page load, on a
  same-origin `POST` route, and rate-limit it per client address.
- **Routes**: call `Check` on every API route. `Get` still checks the cookie alone, for routes the page cannot add
  a header to (an `<img>`, as `user_photo.Handler`, or a download link): keep such routes read-only.
- **The client address** is the service's view of the caller (behind a proxy, the address the proxy reports). The
  package never reads `r.RemoteAddr` or a forwarding header itself.
- **Alarm**: `auth_audit.Alarm` (`AlarmFunc` adapts a function, `MemoryAlarm` is for tests) receives a `Warning`
  with the rule (`Kind`), the user, the session's public id, the client address, the User-Agent, the reason and
  the action taken; never a token or a token hash. It runs on the request's path after the refusal is decided,
  so keep it quick; a panic in it is logged and the refusal stands.

## Audit store in PostgreSQL (`module/auth_audit/pgsink`)

`pgsink.DBSink` is an `auth_audit.Sink` that writes each event as one row of a table the service names. It is a
package of its own, so `module/session` and the other writers of audit events do not import dxlib's database code.

    db := credentials.NewPostgresConnection("audit", "audit-db.example.test:5432", "audit", "postgres/audit-writer", p)
    db.ConnectionOptions = "sslmode=verify-full sslrootcert=/etc/ssl/db-ca.pem"
    sink, err := pgsink.NewDBSink(db, "auth.auth_events")

- **Append-only**: the sink only inserts, with no `RETURNING`, so the role it connects as holds `INSERT` on the
  columns it writes and nothing else. The table is owned by another role (an owner is not bound by grants). The writer cannot read,
  change, delete, truncate, alter or drop the table, nor set `id` or `recorded_at`; the tests check each of these
  is refused with SQLSTATE 42501.
- **Parameterised**: every statement is an `INSERT` dxlib builds from fixed column names, every value bound as a
  parameter. The table name is the only text that reaches the statement: `table` or `schema.table`, each a
  lower-case letter or `_` followed by up to 62 lower-case letters, digits or `_`; anything else is refused by
  `NewDBSink`. The tests put SQL, quoting, placeholder and JSON payloads into every field, `Detail`'s keys and
  values included, and read them back unchanged.
- **Every attempt is stored**: PostgreSQL refuses a NUL character, and bytes that are not UTF-8, in `text` and
  `jsonb`. The sink stores U+FFFD in their place, so a login name holding one cannot make the audit record of that
  attempt fail. Everything else is stored as given.
- `Detail` is stored as a JSONB object of strings (`{}` when empty); a zero `Time` is stored as now. `Write`
  returns once the row is committed, or with the database's own error, naming the table and the event's kind.
- Credentials come from a `credentials.Provider` through `credentials.PostgresConnection`; a plain
  `*databases.DXDatabase` also fits the `Database` interface.

The table and its grants (the service picks the schema, table and role names):

    CREATE TABLE <schema>.<table> (
        id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
        occurred_at timestamptz NOT NULL,
        recorded_at timestamptz NOT NULL DEFAULT now(),
        kind        text NOT NULL,
        user_uuid   text NOT NULL,   -- empty for a refused login of an unknown name
        actor_uuid  text NOT NULL,
        session_id  text NOT NULL,
        outcome     text NOT NULL,
        reason      text NOT NULL,
        detail      jsonb NOT NULL
    );
    -- Owned by a role other than <writer>.
    REVOKE ALL ON <schema>.<table> FROM PUBLIC;
    GRANT USAGE ON SCHEMA <schema> TO <writer>;
    GRANT INSERT (occurred_at, kind, user_uuid, actor_uuid, session_id, outcome, reason, detail)
        ON <schema>.<table> TO <writer>;

The grant names the columns, so the writer cannot set `id` (`OVERRIDING SYSTEM VALUE`) or `recorded_at`: both
always come from the database, the server's own record of the order and time each row arrived. The identity
column needs no grant on its sequence. Readers of the trail get a separate role with `SELECT`. The
tests run with the other PostgreSQL tests (`postgres:18.7`):

    tools/test-postgres.sh -v           # PODMAN=... names the container command (default podman)

## Activity record (`module/audit_log`)

The activity record says who did what, on which record, and with what result. A line never changes. It works on
PostgreSQL, MariaDB, SQL Server and Oracle.

1. A service writes a line to the outbox, in the transaction of the change that the line is about (`WriteActivity`).
2. The recorder copies the line to the log, gives it an id, and seals it (`ActivityRecorder.Record`).
3. The archiver moves old lines to the archive (`ActivityArchiver.Archive`).

### Tables

`audit_log.SchemaStatements(databaseType, set)` gives the SQL statements of a set, in the order to run them. Give
them to [`general.RunSchemaChanges`](#run-the-schema-changes), or run them yourself. Each set can have a database of its own.

| Set | Tables | Database |
| --- | --- | --- |
| `SchemaSetActivityOutbox` | `user_activity_log_outbox`, `user_activity_log_outbox_counter` | each database whose changes are recorded |
| `SchemaSetActivityLog` | `user_activity_log`, `user_activity_log_archive`, view `v_user_activity_log` | one for the log |
| `SchemaSetErrorLog` | `error_log`, view `v_error_log` | the one that `DoError` writes to |

    statements, err := audit_log.SchemaStatements(base.DXDatabaseTypePostgreSQL, audit_log.SchemaSetActivityLog)
    for _, s := range statements { // one at a time, without parameters
        _, err = db.Connection.Exec(s)
    }

- The text of a set does not change after a release. A later change comes as a further set.
- **Oracle**: a schema is a user. Make the users `AUDIT_LOG` and `GENERAL` first, with a quota on their tablespace.
- **MariaDB** has no schemas: the name of a table is `` `audit_log.user_activity_log` ``, with the dot in it. Use the
  character set `utf8mb4`. The times are texts in UTC, as dxlib keeps them.
- **SQL Server**: use a database with a UTF-8 collation. With another one, a character that the collation does not have
  is lost. The recorder then seals what the database kept, and warns with `activity_text_changed`.
- **A service with its own `audit_log.user_activity_log`** keeps it and keeps calling `DxmAudit.Init`. It cannot have
  `SchemaSetActivityLog` in the same database. A service with the tables of this section calls
  `InitWithSchema(errorLogDatabaseNameId, activityLogDatabaseNameId)`; `UserActivityLog` is then for reading only.

### Write a line

    line, err := audit_log.WriteActivity(ctx, dtx, audit_log.Activity{
        AppNameId: "shop", ActivityName: "item.rename", ResultStatus: audit_log.ActivitySucceeded,
        StartTime: start, EndTime: time.Now(), ActorKind: "user", UserUID: userUID,
        IPAddress: browserAddress, IPAddressWebApp: webAppAddress,
        RecordKind: "item", RecordUID: itemUID, RecordName: name,
        ChangedFields: utils.JSON{"name": utils.JSON{"old": oldName, "new": name}},
    })

- Write the line as the last step of the transaction. The lines of one app get the numbers 1, 2, 3 without a gap, so a
  second transaction that writes a line of the same app waits until the first one ends.
- Use the isolation level READ COMMITTED (`databases.LevelReadCommitted`). A higher level can fail on the counter.
- After an error the line and its number are taken back, and the transaction can go on. The service decides if the
  change may be saved without its line.
- An activity that takes time gives two lines: one with `ActivityStarted`, and one with the result. The second one has the
  UID of the first one in `PreviousActivityUID`.
- `IPAddress` is the address of the browser. `IPAddressWebApp` is the address of the web application that made the call
  for the browser. Both may be empty.
- `UserId`, `APITitle`, `Method` and `StatusCode` are for a service whose lines come from an API request. Other services
  leave them empty.
- **Never put a secret in a line**, such as a password or a token.
- A name or a text to read is cut when it is too long, with `...` at its end: `ErrorMessage` at 16000 bytes. A value that
  names something, such as a UID, is refused when it is too long. So is a `ChangedFields` with more than 32000 bytes of
  JSON.

### Record and seal

    recorder := &audit_log.ActivityRecorder{
        OutboxDatabaseNameId: "shop", LogDatabaseNameId: "audit", Alarm: alarm,
        SealKeys: audit_log.ActivitySealKeys{CurrentVersion: 1, SecureMemoryKeys: map[int32]string{1: "activity-seal-1"}},
    }
    n, err := recorder.Record(ctx) // again every few seconds

`recorder.RecordOwnLine(ctx, activity)` writes a line about the work of the recorder itself, such as the result of a check
of the seals or a move to the archive. Such a line has no number of an outbox, and its `ActorKind` is
`activity_recorder`.

The seal of a line is an HMAC-SHA-256 over all its columns and the seal of the line before it. The keys are in
`secure_memory.Manager` of dxlib, with 32 bytes or more each. For a new key, add its version and set `CurrentVersion`.
Keep the old keys, because the old lines are checked with them. The seal covers each value in the form that the database
keeps, so a text that was changed and still reads as the same value is a changed line too.

A lost line or a wrong reference does not stop the recorder. It records what it has, and gives a warning to `Alarm`:

| Warning | Meaning | What to do |
| --- | --- | --- |
| `activity_lines_missing` | Numbers of an app are missing in the outbox. The log gets a line `activity_record.lines_missing` about them, together with the next line of the app. | Find out who deleted lines from the outbox. |
| `activity_story_broken` | A line names a line before it that is not there, or that it cannot follow. The line has a `recorder_note`. | Look at the service that wrote it. |
| `activity_text_changed` | The database of the log keeps a text in another form than the outbox. | Look at the character set or the collation. |
| `activity_outbox_numbers_reused` | The outbox came from a backup and gives numbers again that the log has. Nothing is recorded for this app, and `Record` gives an error. | Stop the app and run `RestoreOutboxNumbers`. |

Two conditions can stay for many calls: the newest lines of an app are missing, or the numbers are given again. One
`ActivityRecorder` warns once about each of them, and again when the numbers change or the condition comes back. So keep
one `ActivityRecorder` for all calls. A new one, such as after a restart of the service, warns again. For the numbers
that are given again, each call of `Record` also gives the error.

`CleanOutbox` deletes the lines of the outbox that were recorded longer ago than a time that you give. Use
`OutboxKeepTime` (7 days). When the log comes back from a backup that is not older, the recorder fills it again.

### Check, archive and read

    point, err := audit_log.CheckActivitySeals(ctx, "audit", keys, lastPoint) // the zero value checks everything

The check covers the log and the archive. It names the first line that was changed, deleted or put in between.
**The seals do not show that the newest lines are deleted.** Only a check that starts from a kept check point shows
that. So keep the check point of each check outside the database of the log.

`Archive(ctx, before, maxLines)` moves the oldest lines that were recorded before a time. It checks their seals first,
and moves nothing when one is wrong. The newest line stays in the log. A line keeps its id and its seal.

`ListActivities` gives lines with a filter, page by page, and `GetActivityStory` gives the start and the end of one
activity. Both give the lines of every organization, unless the filter names one: the service checks what its user may see.

### Rights in the database

Give each of these an account of its own. The account of a service must have no right on the log.

| Account | Outbox | Counter | Log | Archive |
| --- | --- | --- | --- | --- |
| Service (`WriteActivity`) | SELECT, INSERT | SELECT, INSERT, UPDATE | | |
| Recorder | SELECT | SELECT | SELECT, INSERT | SELECT |
| Archiver | | | SELECT, DELETE | SELECT, INSERT |
| Reader, and the check of the seals | | | SELECT | SELECT |
| `CleanOutbox` | SELECT, DELETE | SELECT | SELECT | SELECT |
| `RestoreOutboxNumbers` | SELECT, UPDATE | SELECT, INSERT, UPDATE | SELECT | SELECT |

On PostgreSQL the service also needs USAGE on the sequences of the outbox and the counter, and each account USAGE on the
schema `audit_log`. The recorder uses two databases, so it can have two accounts.

## Settings and schema changes (`module/general`)

`general.SchemaStatements(databaseType, set)` works as the one of `audit_log`. `SchemaSetProperty` makes
`general.property`, the table of `DxmGeneral.Property`. `SchemaSetSchemaMigration` makes `general.schema_migration`, the
list of the schema changes that ran in this database: the part, the version, the checksum of the text, the version of the
app, the status and the times.

`general.RunSchemaChanges` runs the changes that are missing, one runner at a time, and keeps the list.

### Run the schema changes

The app gives one list with all its changes, also those that ran before:

    //go:embed changes/*.sql
    var files embed.FS

    func schemaChanges(databaseType base.DXDatabaseType) ([]general.SchemaScript, error) {
        first, err := general.SchemaMigrationScript(databaseType) // makes general.schema_migration: part "general", version 1
        if err != nil {
            return nil, err
        }
        errorLog, err := audit_log.SchemaStatements(databaseType, audit_log.SchemaSetErrorLog)
        if err != nil {
            return nil, err
        }
        item, err := files.ReadFile("changes/shop_0001_item.sql")
        if err != nil {
            return nil, err
        }
        return []general.SchemaScript{
            first,
            {PartNameId: "audit_log", Version: 1, Name: "error log", Statements: errorLog},
            {PartNameId: "shop", Version: 1, Name: "item", Statements: general.SchemaFileStatements(item)},
        }, nil
    }

    // In the installer: stop the app, make a backup, and then
    changes, err := schemaChanges(databaseType)
    if err != nil {
        return err
    }
    ran, err := general.RunSchemaChanges(ctx, databaseNameId, appVersion, changes) // ran: what this call ran, also with an error

**The list**

- The changes run in the order of the list. The versions of a part go up. A part can come after the part that it needs.
- A change that ran is never edited: `SCHEMA_CHANGE_EDITED`, and nothing runs. A correction is a new change with the next
  version. A new change is refused too when its part has a row with a higher version, also when the list does not have that
  version: `SCHEMA_CHANGE_OUT_OF_ORDER`.
- The project gives the versions of the sets of `audit_log` and of `SchemaSetProperty` (part `general`, from 2), in the
  order in which it takes them. The text of a set never changes.
- `DxmUserManagement.PostgreSQLSchema()` can give another text after an upgrade of this module or with another setting.
  Save the text as a file of the project, and use the file. When the text changes, add the new one as the next version.
- `SchemaFileStatements` splits a file at each ";" at the end of a line. When a statement has such a ";" inside, such as
  the body of a function, put it in `Statements` yourself. On PostgreSQL the whole text can be one statement.
- A change has no statement that ends a transaction, such as `COMMIT`. On PostgreSQL and SQL Server it also has none that
  cannot run in a transaction, such as `CREATE INDEX CONCURRENTLY`.
- Each change runs in a session of its own, so a setting that it makes, such as `SET search_path`, ends with it. On MariaDB
  and Oracle no statement may need something that an earlier statement of the change left in the session: a setting (`SET`,
  `ALTER SESSION`), a variable or a temporary table. After a failure the next call goes on with the statement that failed, in
  a new session. So write the schema in each name.
- Rows that the list does not have stay as they are, because another app may have written them. Two apps that share a
  database do not share a part, other than version 1 of `general`.

**After a failure**

The runner stops at the first change that fails, with `SCHEMA_CHANGE_FAILED`, the statement and the error of the database.
Correct the cause or the text, and call it again. When the commit gave the error, nobody knows if it is saved. On PostgreSQL
and SQL Server the next call reads that in the database and goes on. On MariaDB and Oracle it can need a person: see the last
row.

| Engine | What stays | The next call |
| --- | --- | --- |
| PostgreSQL, SQL Server | Nothing. A change and its row are one transaction, so there is no row with `FAILED` | runs the change from its first statement |
| MariaDB, Oracle | The statements before the one that failed, because these engines save a change of a table at once. The row has the status `FAILED`, and its `file_hash` says how many statements ran, with their checksum | goes on with the statement that failed. That statement and those after it may have another text. Those that ran may not: `SCHEMA_CHANGE_EDITED` |
| MariaDB, Oracle, when the program or the connection stopped in the middle of a statement, or the commit of a statement gave an error | The same, with the status `STARTED`. Nobody knows if that statement is saved | stops with `SCHEMA_MIGRATION_UNFINISHED` and names the statement |

For the last case, look in the database. When the statement ran, take it back by hand, or change its text so that it can run
again. Then call this, and start again; the runner goes on with that statement:

    m, err := general.SchemaMigrationsOf(databaseNameId)
    err = m.Finish(ctx, "shop", 3, false) // false: with true, Finish refuses a change that the runner did not end

When it was the last statement of the change and it ran, you can write that the change succeeded. Call this after `Finish`:

    err = m.Record(ctx, script.Change(), appVersion)

On MariaDB and Oracle, put one change of a table in one statement. Oracle makes a trigger or a procedure also when its text
is wrong. The runner takes that as a failure of the statement, so write `CREATE OR REPLACE` there. It does not see this for an
object that a PL/SQL block makes.

**One runner at a time**

The runner has a lock of the database on the connection that does the work. A second runner waits until its `ctx` ends
(`SCHEMA_LOCK_NOT_FREE`); give a `ctx` with a time limit. Each change has a connection of its own, so the lock is free for a
moment between two changes, and the two runners can share the changes. Each runner reads the list again when it has the lock,
so each change still runs once.

- **PostgreSQL**: connect to the server itself, not through a pooler that gives each transaction another connection.
- **Oracle**: the account needs `EXECUTE` on `DBMS_LOCK` and the rights to make tables in the other schemas.
- **MariaDB**: the lock is of one server. With a cluster, run all installers on the same node.

**At the start of the app**

The app compares its list with the database, and does not start when a change is missing, edited or not finished:

    m, err := general.SchemaMigrationsOf(databaseNameId)
    have, err := m.List(ctx)
    var wanted []general.SchemaChange
    for _, s := range changes {
        wanted = append(wanted, s.Change())
    }
    difference := general.CompareSchema(wanted, have)
    if len(difference.Missing)+len(difference.Edited)+len(difference.Unfinished) > 0 {
        return fmt.Errorf("the database does not have the tables of this app: %+v", difference)
    }

`None()` also counts `Unknown`, the rows that the list does not have. Use it only when no other app shares the database.
Otherwise neither app would start. `Unfinished` has the rows of all apps: while a change of the other app is not finished, this
app does not start either. To prevent that, leave out the rows of `have` whose part is not one of this app.

`SchemaVersions(have)` gives the version of each part.

**A database that has the tables already**

Call `RunSchemaChanges` with only `SchemaMigrationScript`. Then write each change that is there with
`m.Record(ctx, script.Change(), appVersion)`. After that, call `RunSchemaChanges` with the whole list.

**A program that runs its changes itself** uses `Start`, `Finish` and `Record` of `SchemaMigrations`, and makes sure that
one of it runs at a time. `RunSchemaChanges` does not go on with a change that such a program started and did not end.

The tests of both modules, and of the counter of `module/form_number_management`, run on the four engines, each in a
throwaway container:

    tools/test-activity-record.sh -v                  # ENGINES="postgres mariadb" starts only these

## Passkeys (`module/passkey`)

WebAuthn registration and login as a relying party, on `github.com/go-webauthn/webauthn` (BSD-3-Clause).

- **Passkeys only**: every credential is discoverable (`residentKey: required`) and made and used with user
  verification (`userVerification: required`); an answer without the UV flag is refused. A credential the
  client reports as not discoverable (`credProps.rk: false`) is refused. A user may hold several
  (`Config.MaxPerUser`, default 20); a new registration excludes the user's own.
- **Flow**: `BeginRegistration(ctx, User)` and `BeginLogin(ctx)` return the options for
  `navigator.credentials.create()` / `.get()` as JSON (`{"publicKey": ...}`) and a handle the page sends back
  with the browser's answer; `FinishRegistration(ctx, userUUID, handle, name, body, Client)` stores the passkey
  under a name (`CheckName` tells the user what is wrong with one), and `FinishLogin(ctx, handle, body, Client)`
  starts the session through `session.Store.Create` with the auth method `passkey` and returns its token. Bodies
  are read up to 64 KiB. No go-webauthn type is part of the API.
- **Rate-limit `BeginLogin`**: anyone may call it, before any login, and each call keeps a challenge in Valkey
  for `ChallengeTTL`. The service must rate-limit the endpoint that calls it (per client address), or a client
  that loops on it fills Valkey's memory.
- **Challenges** live in Valkey under `<KeyPrefix>c:<hex SHA-256 of the handle>` for `ChallengeTTL` (default and
  longest 5 minutes), not in a table, through `credentials.RedisConnection`. Each is taken (read and deleted in one
  step) before the answer is checked, so it works once, also when the answer is refused. A registration challenge
  is bound to the user it was started for and cannot be used to log in, nor a login challenge to register.
- **Login**: the authenticator names the user (the user handle is the user uuid's 16 bytes, so the service's
  uuids should be random, v4 or v7, never v1); the passkey must belong to that user. Then the service's
  `Accounts.LoginProfile` gives the profile, or an error that refuses the login (disabled, deleted, locked). The
  new signature counter and flags are stored before the session starts; a counter that goes back (a copied
  key) or a backup-eligible flag that changes refuses the login. The backup state is stored too, so `List`
  shows a device-bound passkey the platform later synced as synced from its next login.
- **Never the last way in**: `Remove` refuses the user's last passkey (`ErrLastWayIn`) unless
  `Accounts.HasPassword` says the user has a password; an error from it refuses too. The store counts and
  deletes in one transaction with the user's rows locked, so two removals at once cannot take both of the last
  two. Another user's passkey answers `ErrNotFound`, as a missing one does.
- **Audit**: registrations and removals (`credential_registered`, `credential_removed`), refused ones with
  their real reason (a refused `BeginRegistration` and a malformed user uuid included), and failed logins
  (`login_failed`) go to the `auth_audit.Sink`; `BeginLogin`'s errors are not, since no user or answer exists
  yet and it fails only when the challenge cannot be stored; a successful login is
  audited once, by the session store, with the passkey's id in its detail (`session.LoginInfo.AuditDetail`). A
  registration whose audit record cannot be written is refused and the passkey deleted.
- **Errors**: a refused ceremony returns an error wrapping `ErrRefused` whose text holds the real reason; answer
  the browser with 400 or 401 and log the text. It wraps the cause too, so `errors.Is` finds `ErrDuplicate` or
  `ErrTooMany` when the store refused the passkey. Its cause may also be `ErrNotFound` or the service's own
  error, so test for `ErrRefused` first.

The Valkey user of the challenges needs, under its own prefix:

    ACL SETUSER <user> on ><password> resetkeys ~<KeyPrefix>* resetchannels -@all +ping +select +eval +evalsha
      +script|load +set +get +del

The passkeys are kept by a `CredentialStore`. `DBStore` keeps them in a PostgreSQL table the service names
(`table` or `schema.table`), through dxlib's databases package, with fixed column names and every value bound as
a parameter. It takes any `Database` with dxlib's `Tx` (a `*databases.DXDatabase`):

    CREATE TABLE <schema>.<table> (
        id              text PRIMARY KEY,           -- credential id, base64url
        user_uuid       uuid NOT NULL,
        name            text NOT NULL,
        credential      text NOT NULL,              -- the WebAuthn credential record, JSON
        backup_eligible boolean NOT NULL,
        backup_state    boolean NOT NULL,
        created_at      timestamptz NOT NULL,
        last_used_at    timestamptz
    );
    CREATE INDEX ON <schema>.<table> (user_uuid);
    GRANT SELECT, INSERT, UPDATE, DELETE ON <schema>.<table> TO <service role>;

`MemoryStore` is for tests. The tests that need PostgreSQL start a throwaway `postgres:18.7` container, make a
schema, that table and a role with only those grants for each test:

    tools/test-postgres.sh -v           # PODMAN=... names the container command (default podman)

`tools/test-valkey.sh` runs the passkey tests that need Valkey. Without `DXLIB_MODULE_TEST_POSTGRES` or
`DXLIB_MODULE_TEST_VALKEY` set, `go test ./...` skips them.

## Sign in with OpenID Connect (`module/oidc_sign_in`)

Sign-in with an OpenID Connect provider, for example Google or Microsoft 365, on `github.com/coreos/go-oidc/v3` (Apache-2.0) and
`golang.org/x/oauth2` (BSD-3-Clause). One `SignIn` serves one provider:

    store, err := oidc_sign_in.NewDBStore(database)
    google, err := oidc_sign_in.New(oidc_sign_in.Config{
        Provider:             "GOOGLE",             // nameid in user_identity_provider
        ClientID:             clientID,
        ClientSecret:         readSecret,           // func(ctx) (string, error), called for each sign-in
        RedirectURL:          "https://app.example.test/sign-in/callback",
        KeyPrefix:            "myapp:oidc:",
        RequiredOrganization: "example.test",       // optional; for Google the hosted domain (hd)
    }, valkeyConnection, store, sessions, accounts, auditSink)

    INSERT INTO user_management.user_identity_provider
        (nameid, name, issuer_address, user_claim_name, organization_claim_name)
    VALUES ('GOOGLE', 'Google', 'https://accounts.google.com', 'sub', 'hd');

- **Start**: `BeginSignIn(ctx, returnPath)` gives an address and a cookie. Set the cookie and redirect to the address.
  `returnPath` is a path of the own site; anything else is `ErrReturnPath` (answer 400).
- **Finish**: the endpoint at `RedirectURL` calls `FinishSignIn(ctx, request, Client)`. On success, set the session
  cookie and call `WriteContinue(w, result.ReturnPath)`. On any error, call `WriteRefused(w)`.
- **`WriteContinue` is a page, not a redirect**: a browser does not send a `SameSite=Strict` session cookie along a
  redirect that began at the provider.
- **`WriteRefused` takes no reason**: the browser gets the same answer for an unknown user, a user who is not active and a
  user with another identity. The error (it wraps `ErrRefused`), the log and the audit record hold the real reason. None
  of them holds the client secret, the code or a token.
- **Rate-limit the endpoint of `BeginSignIn`** for each client address: anyone may call it, and each call keeps a record in
  Valkey for `StateTTL`.
- **State**: the state, the nonce and the PKCE verifier (S256) are 256 random bits each. They live in Valkey under
  `<KeyPrefix>s:<hex SHA-256 of the state>` for `StateTTL` (default and longest 10 minutes). The record is taken (read and
  deleted in one step) before any check, so a state works once, also when a later check fails. The cookie
  `__Host-oidc_sign_in` binds it to the browser. One browser runs one sign-in at a time.
- **ID token**: signature with RS256 or ES256 by the keys of the provider, issuer, audience, `azp`, expiry and nonce. With
  `RequiredOrganization`, the organization claim of the token must match; a value in the request does not count.
- **The user** is found by the provider and the claim `user_claim_name`. Use `sub` (`oid` for Microsoft 365). A claim that can change, such as
  `email`, is refused. Then `Accounts.LoginProfile` gives the profile, or an error that refuses the sign-in. The session
  has the auth method `oidc`.

**The first link by email.** The email address is used only when neither the user nor the identity has a link at this
provider. All of these must be true:

- The provider says that the address is verified. Google does so only for an address of gmail.com or a token with `hd`;
  another address makes no link. Microsoft 365 has its own rule, below.
- Exactly one user who is not deleted has the address, compared without the case of A to Z, and this user is active.
- The user has no password: no live row in `user_password`, and `Accounts.HasPassword` says no.
  `UserCreate`, `UserCreateV2` and `UserCreateBulk` of `module/user_management` always store a password, so their users do
  not link by email. A user of `UserCreateWithoutPassword`, or one who has only a passkey, has no password and does.
  `Config.LinkUsersWithPassword` lifts this rule. Then whoever controls the mailbox gets into the account without its
  password.
- No link of the user or of the identity was removed before. A removed link does not come back by email.

In the other cases an administrator adds the link with `UserIdentityCreate`: the user, the provider and the value of the
claim (`provider_user_id`). `UserIdentitySoftDelete` removes one. See "Users who sign in with a provider". The audit record
`credential_registered` is written before a link by email is stored; the two handlers write none, and the row has who added
and removed the link. The address in `user.email` decides who gets the account, so let only an administrator write it, or verify a change of it: an endpoint of
`self` `SelfProfileEdit` with the parameter `email` lets each user write their own.

**Microsoft 365** (Entra ID). One `SignIn` serves one tenant:

    Provider:  "MICROSOFT",
    Microsoft: &oidc_sign_in.Microsoft{Tenant: "<tenant id>"}, // and no RequiredOrganization

    INSERT INTO user_management.user_identity_provider
        (nameid, name, issuer_address, user_claim_name, organization_claim_name)
    VALUES ('MICROSOFT', 'Microsoft 365', 'https://login.microsoftonline.com/<tenant id>/v2.0', 'oid', 'tid');

- **The tenant** is a UUID, in small letters in the row. `New` refuses `common`, `organizations`, `consumers`, anything
  else that is not a UUID with hyphens, and the UUID that stands for all personal accounts. `BeginSignIn` refuses a row that
  is not of this tenant or names other claims.
- **Each sign-in**: the issuer and `tid` must be of the tenant. The user is found by `oid`; `user_identity` keeps `oid` in
  `provider_user_id` and `tid` in `provider_organization`. The request asks for the scope `profile` too, because the token
  has no `oid` without it.
- **The first link** takes the address in `email`, or in `preferred_username` when the token has no `email`. Microsoft says
  that both can change and are not guaranteed to be correct, and does not say for each account that the address is verified.
  So this one time the service trusts the administrator of the tenant for it. With `email_verified` false there is no link.
  The other rules above stay.
- **A guest of the tenant** gets no link by email, because another organization controls the address: `idp` names another
  tenant or provider, or the optional claim `acct` is not 0. An administrator adds the link, with the object id that the
  guest has in this tenant, in small letters. Microsoft sends `idp` for a guest by itself; add `acct` to the ID token in the
  app registration to have both.
- Only the worldwide cloud (`login.microsoftonline.com`) is served, not the national ones.

The Valkey user of the states needs, under its own prefix:

    ACL SETUSER <user> on ><password> resetkeys ~<KeyPrefix>* resetchannels -@all +ping +select +eval +evalsha
      +script|load +set +get +del

`DBStore` makes one link at a time in each process, and `Accounts.HasPassword` and the audit sink run inside its
transaction. When they use the same connection pool, the pool needs two connections or more. `Config.OperationTimeout`
(default 5 seconds) bounds the link.

`DBStore` uses the tables of "Tables of user management". Its role needs:

    GRANT USAGE ON SCHEMA user_management TO <service role>;
    GRANT SELECT ON user_management.user_identity_provider TO <service role>;
    GRANT SELECT (id, uid, email, status, is_deleted) ON user_management.user TO <service role>;
    GRANT SELECT (user_id, is_deleted) ON user_management.user_password TO <service role>;
    GRANT SELECT, INSERT ON user_management.user_identity TO <service role>;

`MemoryStore` is for tests. Most tests run against a provider that they start themselves, without a container.
`tools/test-postgres.sh` and `tools/test-valkey.sh` run the ones that need PostgreSQL and Valkey.

## Passwords (`module/password`)

Password login, change and reset. A password is hashed with Argon2id (`golang.org/x/crypto/argon2`), and the hash
is then encrypted by a transit key in the secret store, so a copy of the table alone gives nothing to crack.

- **Hash**: Argon2id with 64 MiB of memory, 3 passes and 4 lanes (RFC 9106, section 4, the second recommended
  option), a 16-byte random salt and a 32-byte tag, kept as a PHC string (`$argon2id$v=19$m=65536,t=3,p=4$...`).
  The password is put in Unicode NFKC first, so the same password typed on two keyboards hashes the same. At
  most `Config.MaxConcurrentHashes` (default 4) hashes run at once, 64 MiB each; a login waits for a slot until
  its context ends. A hash stored with other parameters is replaced at the user's next login.
- **Transit**: the PHC string is encrypted through the `Transit` interface. `OpenBaoTransit` speaks the OpenBao
  (or Vault) transit HTTP API; its token comes from the `credentials.Provider` (the credential's `Password`)
  and is asked for again on HTTP 403, so a rotated token is picked up. `Check` at start-up refuses a key that is
  not `aes256-gcm96`, or is exportable, allows a plaintext backup or is derived. `InsecureTestTransit` is an
  in-memory key ring for tests only: its keys die with the process, and `New` refuses it outside `go test`. Each
  row stores the key version that encrypted it.
- **Bound to its user**: the encrypted value holds the user's uuid beside the hash, and a value read from
  another user's row is refused, so copying your own row over the owner's does not log you in as the owner.
- **Rotation**: after the key is rotated, `RewrapAll(ctx, batch)` re-encrypts every row of an older key version
  with the newest one (transit `rewrap`: the hashes never leave the secret store). A row changed meanwhile is
  left alone and counted. Once it returns no error, older versions may be trimmed (`min_decryption_version`).
- **Policy** (`CheckPolicy` lets a page ask first): 15 to 128 characters (`Config.MinLength`, never below 15;
  `Config.MaxLength`, at most 1024), counted as code points after NFKC; none of the user's context words
  (`Accounts.ContextWords`: username, e-mail, name; words under four characters are ignored); not in the
  `BreachedList`, checked as typed and after NFKC. `HashList` reads SHA-1 lists in the Pwned Passwords download
  format; `RangeAPI` asks a k-anonymity range service (`PwnedPasswordsURL`, or a copy the service runs), sending
  only the first five hex digits of the SHA-1 and asking for padded answers. A list that cannot answer refuses the
  change with its real error, which does not wrap `ErrPolicy`.
- **Login**: `Login(ctx, login, password, Client)` turns the login name into a user uuid through
  `Accounts.FindUser`, asks the `Lockout` first (a locked account, or a lockout that cannot answer, is refused:
  fail closed), checks the password, asks `Accounts.LoginProfile`, and starts the session through
  `session.Store.Create` with the auth method `password`. An unknown user, one without a password, a locked one
  and a password over the 1024-character limit each cost one Argon2id hash too (none when the password is over
  4096 bytes, for any user), so a single refusal does not tell whether the name exists; the lockout, store and
  transit round trips of a known user still add a few milliseconds. Every refusal is written to the
  `auth_audit.Sink` as `login_failed` with its real reason, and a wrong password is also fed to the `Lockout`
  (`Failed`); a success resets it (`Succeeded`).
- **Forced change**: a password set by someone else (`Set(..., mustChange=true)`, the reset-owner command) gives
  `ErrMustChange` at login and no session. `ChangeAndLogin(ctx, login, current, next, Client)` checks the current
  password as a login does, stores the new one, clears `must_change_password`, and starts the session.
  `Change(ctx, userUUID, current, next, Client)` is the same for a logged-in user. Every change ends all of the
  user's sessions (`RevokeAll`) and starts one new session for the caller; a change never overwrites a password
  someone else set meanwhile (`ErrConflict`).
- **Never the last way in**: `Remove` refuses (`ErrLastWayIn`) unless `Accounts.HasPasskey` says the user has a
  passkey. Wire `Manager.Has` to `passkey.Accounts.HasPassword` for the other direction.
- **Lockout**: the `Lockout` interface; `module/password/accountlockout` adapts `module/account_lockout` to it
  with a resolver from user uuid to the numeric user id and login id. Run account_lockout with
  `REDIS_FAIL_THEN_LOCK`: with `REDIS_FAIL_KEEP_UNLOCK` it answers "not locked" while Redis is down.
- **Reset-owner host command**: `RunResetOwner(ctx, m, owner, args, stdout, stderr)` is run by the service from
  its own binary on the server (`myservice reset-owner --confirm [--user <uuid>]`), after it has built the
  Manager from its secret store. Without `--confirm` it changes nothing. It ends the account's lockout, sets a
  random 24-character temporary password with `must_change_password`, ends the account's sessions, audits a
  `credential_changed` record whose detail names the host command, and prints the temporary password alone on
  stdout (everything else goes to stderr). The temporary password skips the breached list, so a reset works
  while the list cannot be reached.
- **Audit**: `credential_changed` (`Set`, changes, reset-owner; the actor's uuid when an administrator set it)
  and `credential_removed`, refused ones with their real reason; failed logins as `login_failed`; a successful
  login once, by the session store. No record holds a password.
- **Errors**: a refused login or change wraps `ErrRefused` (and `ErrLocked` for a locked account), its text
  holding the real reason; answer 401 without the detail and log the text. A refused new password wraps
  `ErrPolicy` and one of `ErrTooShort`, `ErrTooLong`, `ErrBreached`, `ErrContextWord`, `ErrSameAsCurrent`,
  `ErrNotUTF8`; that text is safe to show the user.

The transit key and the token's policy (the service's token comes from its `credentials.Provider`):

    bao secrets enable transit
    bao write -f transit/keys/<key> type=aes256-gcm96 exportable=false
    path "transit/encrypt/<key>" { capabilities = ["update"] }
    path "transit/decrypt/<key>" { capabilities = ["update"] }
    path "transit/rewrap/<key>"  { capabilities = ["update"] }
    path "transit/keys/<key>"    { capabilities = ["read"] }

Rotate with `bao write -f transit/keys/<key>/rotate`, run `RewrapAll`, then
`bao write transit/keys/<key>/config min_decryption_version=<newest>`.

`DBStore` keeps the passwords in a PostgreSQL table the service names, through dxlib, with fixed column names and
every value bound as a parameter; it takes any `Database` with dxlib's `Tx`:

    CREATE TABLE <schema>.<table> (
        user_uuid            uuid PRIMARY KEY,
        ciphertext           text NOT NULL,       -- transit ciphertext of the uuid and the Argon2id hash
        key_version          integer NOT NULL,    -- transit key version of ciphertext
        must_change_password boolean NOT NULL,
        changed_at           timestamptz NOT NULL
    );
    CREATE INDEX ON <schema>.<table> (key_version);
    GRANT SELECT, INSERT, UPDATE, DELETE ON <schema>.<table> TO <service role>;

`MemoryStore` is for tests. `tools/test-postgres.sh` runs the `DBStore` tests against `postgres:18.7`, and
`tools/test-openbao.sh` runs `OpenBaoTransit` against an `openbao/openbao:2.6.5` dev server (each test mounts its
own transit engine, key, policy and token). Without `DXLIB_MODULE_TEST_POSTGRES` or `DXLIB_MODULE_TEST_OPENBAO`
set, `go test ./...` skips them.

## User photos (`module/user_photo`)

One profile photo per user, checked, re-encoded and kept in a private bucket. Only the photo route reads it
back, after the caller's right is checked.

- **Upload**: `Set(ctx, caller, userUUID, body)` reads at most `Config.MaxBytes` (2 MiB by default, at most
  8 MiB), counted while reading, so a chunked upload cannot pass the limit. The file is accepted only when its
  own bytes are PNG, JPEG or WebP; the request's Content-Type and file name are never read, so a GIF, BMP, SVG
  or HTML page sent as `image/png` is refused. The service's route checks the caller's CSRF token
  (`session.Session.CheckCSRF`) before calling `Set` or `Remove`.
- **Pixel-bomb limit**: the dimensions are read from the header with that format's own decoder (no other
  registered decoder is ever reached) and refused over `Config.MaxPixels` (16 777 216, 4096x4096) or
  `Config.MaxSide` (8192) before any pixel is decoded. For WebP every frame header is checked as well as the
  canvas, since the decoder allocates by the frame; an animated WebP is refused. A JPEG with more than 64 scan
  markers is refused too: each progressive scan is a pass over every block, and a scan that adds nothing costs
  the file a dozen bytes, so 2 MiB of them kept Go's decoder busy for about six minutes (measured at 4000x4000).
  At most `Config.MaxConcurrentDecodes` (default 1) decodes run at once, each holding its slot until the image is
  scaled and needing up to about `MaxPixels` x 20 bytes meanwhile (320 MiB at the default; a progressive
  four-component JPEG is the worst case); an upload waits for a slot until its context ends. A decoded image
  whose size differs from its header is refused.
- **Re-encoding**: a centred square is cut and scaled to 256x256 (Catmull-Rom), then encoded as lossless WebP
  (`github.com/HugoSmits86/nativewebp`) from the pixels alone: the stored file is RIFF, WEBP and one VP8L
  chunk, so no EXIF, GPS, ICC, XMP or comment survives. Transparency is kept. EXIF orientation is not applied,
  so a camera photo stored sideways with an orientation tag comes out sideways.
- **Storage**: each photo goes under a new random key (`Config.KeyPrefix` + 64 hex digits + `.webp`, nothing
  of the user in it) through the `ObjectStore` interface. `S3Store` speaks the S3 API (tested against
  SeaweedFS; other S3 servers are untested) through `github.com/minio/minio-go/v7`, path-style; its access key
  and secret key are the
  credential's `Username` and `Password` from the `credentials.Provider` (`S3Config.CredentialName`), asked
  for again 30 seconds before `ExpiresAt` and after any answer refusing the credential (`AccessDenied`,
  `InvalidAccessKeyId`, `SignatureDoesNotMatch`, `ExpiredToken`), which is then tried once more. `Check(ctx)`
  at start-up refuses a bucket that does not exist (it never creates one) and one that answers an unsigned
  listing or read with anything but 401 or 403. `MemoryObjectStore` is for tests.
- **The row**: `Store` keeps, per user, the object key and a version that rises by one with every change or
  removal (a removal keeps the row with an empty key, so the version keeps rising). The previous object is
  deleted once the new row is committed; when that fails the change still stands, and `Change.OldObjectErr`,
  the log and the audit record (`old_object_left`) name the key to remove by hand. When the row cannot be
  written, the new object is deleted again.
- **Sessions**: after the commit the profile is loaded through `Profiles` and written into every session of
  the user with `session.Store.PropagateProfile`. `NewProfiles(serviceLoader, store, cfg)` wraps the
  service's own `session.ProfileLoader` and fills `PhotoRef` (`Config.PhotoPath` with the uuid and
  `?v=<version>`, never the object key) and `PhotoVersion` from the `Store`. Give it to
  `session.NewValkeyStore` as the loader, and build every login's profile with `Profiles.LoadProfile` or
  `Profiles.Fill` (the `LoginProfile` of password's and passkey's `Accounts`), so every session carries the
  photo. The profile's `Version` stays the service's own: a photo change never raises it, so the session
  store's version marker stays on the service's scale and a later login or name change is never taken for an
  older copy. When the profile cannot be loaded, the user's cached profiles are dropped (rebuilt on the next
  request), and when even that fails their sessions are ended; `Change.SessionsErr` says which. A
  `*session.PropagationError` (the session store has deleted the sessions) is handed back the same way.
- **The route**: `Handler(sessions, sessionConfig)` serves `GET` and `HEAD`; mount it on a pattern with
  `{uuid}` that matches `Config.PhotoPath`:

      mux.Handle("GET /users/{uuid}/photo", photos.Handler(sessions, sessionConfig))

  It reads the session from the cookie (401 without one), asks `Rights.MayView`, and only then reads the row
  and the object. Another user's photo without the right, a user without a photo, a removed photo and
  anything that is not a uuid all answer the same 404. A photo is served with `Content-Type: image/webp`,
  `X-Content-Type-Options: nosniff`, `Cache-Control: private, max-age=86400` (`Config.CacheMaxAge`),
  `Vary: Cookie`, `ETag: "<version>"` (`If-None-Match` gives 304), `Content-Security-Policy: default-src
  'none'; sandbox` and `Cross-Origin-Resource-Policy: same-origin`; refusals are `private, no-store`. A
  session store or bucket that fails answers 503, the real error in the log.
- **Rights**: `SelfOrPermission{ViewAny, ChangeAny}` (the default with both empty) lets each user see and
  change their own photo, and a session holding the named permission anyone's. A service with other rules
  implements `Rights`. A caller who may not change a photo gets `ErrNotFound`, and the attempt is audited.
- **Deleted with the user**: `DeleteUser(ctx, userUUID, actorUUID)` deletes the row and the object as part of
  deleting the user (the service ends the sessions with `RevokeAll`). When the object cannot be deleted, the
  error and the audit record name its key.
- **Audit**: `photo_changed` and `photo_removed` with the actor's uuid when it is not the user, the version,
  the sizes, and on a failure the real reason (a refused image, a refused right, a store error).
- **Errors**: a refused image wraps `ErrRejected` and one of `ErrTooLarge` (answer 413), `ErrFormat`,
  `ErrTooManyPixels`, `ErrDecode` (422); that text is safe to show the user. `ErrNotFound` is 404.

`DBStore` keeps the rows in a PostgreSQL table the service names, through dxlib, with fixed column names and
every value bound as a parameter:

    CREATE TABLE <schema>.<table> (
        user_uuid  uuid PRIMARY KEY,
        object_key text NOT NULL,        -- '' once the photo was removed
        version    bigint NOT NULL,
        changed_at timestamptz NOT NULL
    );
    GRANT SELECT, INSERT, UPDATE, DELETE ON <schema>.<table> TO <service role>;

The bucket is created by the operator, with no anonymous access, and the service's identity limited to it.
In SeaweedFS (`-s3.config`), an identity with only `Read:<bucket>`, `Write:<bucket>` and `List:<bucket>`, and no
`anonymous` identity that names the bucket; `Check` refuses the bucket whenever an unsigned request gets in.

`tools/test-seaweedfs.sh` runs the `S3Store` tests against `chrislusf/seaweedfs:4.53` with an admin, a photo
identity limited to the test bucket, another limited to another bucket, and an anonymous identity that may
read only a `public-test` bucket (for `Check`'s refusal). `tools/test-postgres.sh` and `tools/test-valkey.sh`
include the package's `DBStore` tests and a test against the real session store. Without
`DXLIB_MODULE_TEST_S3`, `DXLIB_MODULE_TEST_POSTGRES` or `DXLIB_MODULE_TEST_VALKEY`, `go test ./...` skips them.
`FuzzReencode` feeds the image checks arbitrary bytes (`go test -fuzz FuzzReencode ./module/user_photo/`).

`tools/test-mariadb.sh` runs the form number counter of `module/form_number_management`, and the fragments and the
handlers of a user's state of `module/user_management`, against `mariadb:11.4.5`; without `DXLIB_MODULE_TEST_MARIADB`, `go test ./...` skips them. `tools/test-activity-record.sh` runs the
counter on all four engines.
`tools/test-postgres.sh` also runs the edit tests of `module/webapp` and the announcement picture tests of `module/general`.

## Mobile devices (`module/device`, v2.2.0)

Enrolment of native app installs (iOS, Android) as devices of a user, each with its own tokens bound to a key
the device keeps in its Secure Enclave or Android Keystore. `device.New(cfg, conn, registry, audit, alarm,
verifiers...)` returns a `Manager`; `conn` is a `credentials.RedisConnection`, `registry` a `DBStore` (below) or
`MemoryStore` (tests), `alarm` an optional `auth_audit.Alarm`.

- **Enrolment**: for a user the service has signed in on the app, `BeginEnrolment` returns a one-time challenge
  (32 random bytes, base64url; five minutes in Valkey). The install makes a P-256 key pair in the Secure Enclave
  or Android Keystore and calls `Enrol` with its platform, model, OS version, app version and install date, the
  public key (DER SubjectPublicKeyInfo), a signature by that key over `EnrolmentMessage(challenge, key)`, and its
  attestation. The challenge is taken (read and deleted) before anything is checked, so it works once. The device
  is stored `pending`. Two devices never share a key; a user holds at most `MaxDevicesPerUser` (10) devices that
  are not revoked.
- **Attestation**: made over `AttestationChallenge(challenge, key)`, so it vouches for this key and this
  enrolment, not only for the app. On iOS, `AppAttest` checks the App Attest object as Apple lays out (the chain to
  Apple's App Attestation Root CA, embedded and checked by its fingerprint at use; the nonce; the key id; the app id
  `TEAMID.bundle.id`; a zero counter; production, or development when `AllowDevelopment`; the credential id). On
  Android, `PlayIntegrity` checks a standard Play Integrity token whose request hash is the challenge's hex: the
  package, the signing certificate, `PLAY_RECOGNIZED`, `MEETS_DEVICE_INTEGRITY` (or `MEETS_STRONG_INTEGRITY`), the
  age and optionally `LICENSED`; `GooglePlayIntegrity` decodes the token through Google's `decodeIntegrityToken`
  (build its `Service` with `playintegrity.NewService` and the service account the Play Console links). A platform
  listed in `RequireAttestation` refuses an install without a passed attestation; elsewhere one without it (a
  simulator, an emulator, an old device) is enrolled and recorded as such.
- **Verification**: a pluggable second step proves the install is the user's. A `Verifier` (`OneTimeCode` sends a
  numeric code through the service's own `CodeSender`, such as an email to the account's address; ten minutes, a
  hash in Valkey) runs through `StartVerification` and `Verify`, which returns the first tokens. `MaxAttempts`
  (five) counts wrong answers per device, across new codes: a new `StartVerification` replaces the code but not
  the count. At the limit the device is locked out until `TTL` has passed since its last wrong answer, and
  `StartVerification` sends no code meanwhile (`ErrAttemptsExhausted`, saying when one can be sent again); a right
  answer clears the count. The service still limits how often codes are sent to one user or address. A
  method the service decides itself (an administrator, another enrolled device of the user, a QR code shown in a
  signed-in web session) calls `Approve(actor, device, method)`; the device then calls `Claim` once, within
  `ClaimTTL`, with a proof, for its first tokens.
- **Tokens**: an access token (`AccessTTL`, 10 minutes) and a refresh token (`RefreshTTL`, 30 days), 256-bit
  random, kept in Valkey as SHA-256 hashes. Every use carries a proof: the device key's signature over
  `ProofMessage(method, path, unix ms, token, body SHA-256)`, within `ProofSkew` (2 minutes) of the server's clock,
  each proof accepted once. `Authenticate` refuses a token sent with another device's id, a proof that does not
  verify with the device key (a token copied to another device), and a proof used twice; each is reported.
  `Refresh` rotates both tokens; a refresh token used a second time ends every token of the device (it verifies
  again) and is reported, and `Refresh` reads the registry, so a revoked device gets no new tokens.
- **Revocation**: `List` returns a user's devices; `Revoke(actor, user, device, reason)` marks the device revoked
  in the registry, ends its tokens in Valkey at once and marks the device revoked there. Every later step of a
  revoked device (a token, a verification, an approval, a claim) is refused and reported.
- **Audit and alarm**: every enrolment, failed enrolment, verification, failed verification, token issue,
  refused token use and revocation goes to the `auth_audit.Sink` (`device_*` kinds; an unknown or expired token is
  a normal end and is not audited). The refusals a working app never causes go to the `Alarm` as warnings
  (`device_token_wrong_device`, `device_proof_invalid`, `device_proof_replayed`, `device_revoked_used`,
  `device_refresh_reused`, `device_enrol_signature`, `device_attestation_refused`,
  `device_verification_refused`), never with a token, a token hash or a key.
- **Valkey**: give the module a prefix of its own. Its ACL user needs the same commands as the session store's
  (above). Keys: `c:` challenges, `a:` and `r:` tokens, `d:` a device's token set, `k:` a device's key and state,
  `g:` approvals waiting for a claim, `p:` proofs seen (keyed on the device and the signature with s normalised, so
  the same signature with s replaced by n-s is the same proof), and the `OneTimeCode`'s `o:` codes and `f:`
  wrong-answer counts under its own prefix. A device's `d:` set holds only its tokens that still work: a spent
  refresh token leaves it when spent (its key stays until it expires, so a second use is still recognised).
- **The app's side**: build `EnrolmentMessage` and `ProofMessage` byte for byte as their comments say, sign with
  ECDSA P-256 over SHA-256 (`SecureEnclave.P256.Signing` on iOS, `SHA256withECDSA` with an Android Keystore key),
  and send signatures as ASN.1 DER. `TestMessagesAreFixed` pins both layouts.

`DBStore` keeps the devices in a PostgreSQL table the service names (`NewDBStore(db, "schema.table")`, with a
role holding `SELECT, INSERT, UPDATE` on it); enrolments of one user are serialised by a transaction-level advisory
lock, so the device limit holds under concurrent enrolments:

    CREATE TABLE <schema>.<table> (
        id                 uuid PRIMARY KEY,
        user_uuid          uuid NOT NULL,
        platform           text NOT NULL,
        model              text NOT NULL,
        os_version         text NOT NULL,
        app_version        text NOT NULL,
        installed_at       timestamptz,
        enrolled_at        timestamptz NOT NULL,
        public_key         text NOT NULL,          -- base64 DER SubjectPublicKeyInfo
        key_id             text NOT NULL UNIQUE,   -- hex SHA-256 of the public key
        attestation_format text NOT NULL,
        attestation_detail text NOT NULL,          -- JSON object
        status             text NOT NULL,
        verified_method    text NOT NULL,
        verified_by        text NOT NULL,
        verified_at        timestamptz,
        revoked_by         text NOT NULL,
        revoke_reason      text NOT NULL,
        revoked_at         timestamptz,
        last_seen_at       timestamptz
    );
    CREATE INDEX ON <schema>.<table> (user_uuid);

Tests: the attestation checks run offline against a certificate chain each test makes (`go test
./module/device`); the flows run against Valkey (`tools/test-valkey.sh`) and the table against PostgreSQL
(`tools/test-postgres.sh`).

## Credentials from OpenBao (`module/credentials`)

`credentials.OpenBao` is the `credentials.Provider` a service ships: every Valkey, PostgreSQL and object-storage
credential comes from OpenBao (or Vault), through dxlib's vault client (`vault.NewHashiCorpVault`). The service
names each credential once:

    v := vault.NewHashiCorpVault("https://bao.example.test:8200", token, "", "")
    p, err := credentials.NewOpenBao(v, map[string]credentials.OpenBaoSource{
        "valkey/sessions": credentials.KV("secret", "login/valkey"),        // fields username, password
        "objects/photos":  {Kind: credentials.SourceKV, Mount: "secret", Path: "login/objects",
                            UsernameKey: "access_key", PasswordKey: "secret_key"},
        "postgres/app":    credentials.DatabaseRole("database", "login-app"),
    }, credentials.OpenBaoOptions{TokenSource: login})
    err = p.Check(ctx)                    // at start-up: reads every source once
    defer p.Close(ctx)                    // revokes the database leases it issued

- **KV** (version 2): read again on every call, so a holder always gets the newest version. `Version` is the
  KV version, `ExpiresAt` is zero. A holder sees a rotation when its server refuses the old password.
- **Database** (dynamic credentials): one lease per name serves every call. `Version` is the lease id and
  `ExpiresAt` its end. Near the end (`RenewBefore`, one minute, or half the lease when shorter) it is renewed;
  once it cannot be renewed past that (the role's `max_ttl`, a lease revoked out of band) a new lease is issued
  and the old one is left to run out, so transactions still on it finish. A holder whose server refused the
  credential calls `Invalidate` (the optional `credentials.Invalidator` interface) and gets a new lease.
- **The provider's own token**: every lease is a child of it, and OpenBao revokes them all when it ends. The
  provider renews it (`auth/token/renew-self`) near its end, caps each `ExpiresAt` at its end, and asks the
  optional `TokenSource` for a new token when OpenBao refuses the current one or it cannot be renewed. A 403 alone
  does not replace the token: OpenBao answers 403 for a path outside the token's policy too, so the provider asks
  `auth/token/lookup-self` first and keeps a token OpenBao still accepts, with its leases. Give the service a
  periodic token (or an auth method that issues one). The token handed to the vault client is the service's
  bootstrap secret; it is the one value not read through the provider.
- **Idle services need a `TokenSource`**: the token is renewed only inside a `Credential` call; there is no
  background loop. A service that can go without a call (a transaction, a Valkey command) for longer than its
  token has left, a periodic token's period or a one-hour AppRole or Kubernetes login overnight, loses the token
  and every lease it issued while idle. With a `TokenSource` the next call takes a new token and new leases;
  without one every call fails with OpenBao's 403 from then on.
- **TLS**: an http:// address is refused (`AllowHTTP` is for a local test server only), and so is a client that
  does not verify the certificate (`VAULT_SKIP_VERIFY`, which dxlib's client reads from the environment). Give
  the CA with `VAULT_CACERT`. The namespace is the one in `OpenBaoOptions.Namespace`, never `VAULT_NAMESPACE`.
- **A client of its own**: the provider sets the vault client's namespace and replaces its token, so give it a
  `DXHashicorpVault` the service does not also read its configuration with. A lease issued under a token that was
  replaced is replaced too, at once: it ends with its token.
- **Errors** name the OpenBao address, the credential's name, the path and OpenBao's own status and text.

The token's policy, for the sources above:

    path "secret/data/login/*"          { capabilities = ["read"] }
    path "database/creds/login-app"     { capabilities = ["read"] }
    path "sys/leases/renew"             { capabilities = ["update"] }
    path "sys/leases/revoke"            { capabilities = ["update"] }
    path "auth/token/renew-self"        { capabilities = ["update"] }
    path "auth/token/lookup-self"       { capabilities = ["read"] }

A database role whose revocation ends the user's sessions before dropping it, so a revoked or expired lease
leaves no session behind and the role can be dropped:

    creation_statements   = CREATE ROLE "{{name}}" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}';
                            GRANT USAGE ON SCHEMA <schema> TO "{{name}}"; GRANT ... ON <schema>.<table> TO "{{name}}";
    revocation_statements = SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '{{name}}';
                            REVOKE ALL ON ALL TABLES IN SCHEMA <schema> FROM "{{name}}";
                            REVOKE ALL ON ALL SEQUENCES IN SCHEMA <schema> FROM "{{name}}";
                            REVOKE USAGE ON SCHEMA <schema> FROM "{{name}}"; DROP ROLE IF EXISTS "{{name}}";

### PostgreSQL connections (`credentials.PostgresConnection`)

The PostgreSQL counterpart of `RedisConnection`: a dxlib `databases.DXDatabase` pool opened with the provider's
credential. Its `Tx` is the one the `DBStore`s of `module/password`, `module/passkey`, `module/user_photo` and `module/device` take:

    db := credentials.NewPostgresConnection("login", "db.example.test:5432", "app", "postgres/app", p)
    db.ConnectionOptions = "sslmode=verify-full sslrootcert=/etc/ssl/db-ca.pem"
    store, err := password.NewDBStore(db, "login.passwords")

- It asks the provider again near `ExpiresAt` (`RenewBefore`, one minute, or half the credential's lifetime),
  on `Refresh` (a rotation notice), and when PostgreSQL refuses the credential as a transaction begins (SQLSTATE
  28P01 or 28000). A renewed lease only moves the expiry; a new credential opens a new pool and new transactions
  go to it. The old pool is closed when its last running transaction ends, so a rotation loses no work, and the
  sessions (in Valkey, or any table) are untouched.
- A callback runs at most once. Before it runs, a refused credential is retried on a new pool and a connection
  the server had ended (SQLSTATE 57P01, as a revoked lease ends its user's sessions) on the same pool.
- The connection string is built here with every value quoted, so a password cannot add keywords;
  `ConnectionOptions` may not set the user, password, host, port or database. A failed attempt leaves no pool
  running; the next waits `RetryMin` (1 s), doubling up to `RetryMax` (30 s).

The tests start OpenBao (`quay.io/openbao/openbao:2.7.2`), PostgreSQL (`postgres:18.7`) and Valkey in one pod,
so OpenBao's database engine reaches PostgreSQL; each test mounts its own engines, schema, role and policy:

    tools/test-credentials.sh -v        # PODMAN=... names the container command (default podman)

They cover KV versions, one lease per name, renewal past the first TTL (a login still works), a new lease at
`max_ttl`, a transaction open across a rotation, a lease that ran out while idle, a revoked lease replaced once for
eight transactions refused together, token renewal, a revoked token replaced from the `TokenSource` as a
transaction begins, a token at its explicit max TTL replaced with its lease, a 403 on a path outside the policy
leaving the token and its leases alone, 403s answered together taking one new token, a token that ended
while the service was idle replaced on the next call, and a Valkey password rotated
in KV with the data kept. Without `DXLIB_MODULE_TEST_OPENBAO` they are skipped.

## Dependencies

Every new or upgraded dependency is scanned and its licence checked before the change is committed.
From the repo root, after `go get` and `go mod tidy`:

    syft dir:. -q -o cyclonedx-json=/tmp/dxlib_module-sbom.cdx.json
    grype sbom:/tmp/dxlib_module-sbom.cdx.json
    osv-scanner scan source -r .
    govulncheck ./...
    trivy fs --scanners vuln .

The databases disagree at times, so all five run and the union counts. Trivy cannot tell whether code
calls a vulnerable package, so `.trivyignore` at the repo root repeats the accepted GO-2026-5932 with an
expiry date.

Every dependency must be open source under an OSI-approved licence; syft lists the licences from the
module cache after `go mod download`:

    SYFT_GOLANG_SEARCH_LOCAL_MOD_CACHE_LICENSES=true syft dir:. -q -o syft-json \
      | jq -r '.artifacts[] | [.name, .version, ([.licenses[]?.value] | join(" | "))] | @tsv' | sort

An empty licence column or a `sha256:` value means syft could not name it: read the package's licence
file in `$(go env GOMODCACHE)`. The commit message records the scan result and the licences.

### Accepted findings: `.dependency-allowlist.json`

A finding that no version change can clear is recorded in `.dependency-allowlist.json` at the repo
root. The pre-commit dependency scan reads it, so an entry can arrive in the same commit as the
dependency it covers:

    {"licences":           {"<name>[@<version glob>]": "<SPDX licence, checked by hand>"},
     "licence_exceptions": {"<name>[@<version glob>]": "<why the owner accepted it>"},
     "vulnerabilities":    {"<GO-, GHSA- or CVE- id>": "<why the owner accepted it>"}}

A vulnerability is accepted only on the owner's word, and only with proof from govulncheck that no
dxlib_module code calls the vulnerable package: its report must say the code is affected by 0
vulnerabilities, with the finding listed under modules that are required but not called. The entry
says why, when it was accepted and when to look at it again. It is removed once a fixed release
exists.

Current entries:

- `GO-2026-5932` in `golang.org/x/crypto`, accepted 2026-10-05, the same acceptance as the entry in
  dxlib's `.dependency-allowlist.json`. The advisory declares `golang.org/x/crypto/openpgp`
  unmaintained and unsafe by design, and it covers every release of the module (introduced at v0, no
  fixed version), so no upgrade clears it. dxlib_module imports nothing from the module; it is
  required only through dxlib, which uses `argon2` and `bcrypt`. Nothing imports openpgp, and
  govulncheck reports the package is not called. Review by 2027-04-05, or sooner if a fix appears.

- `GHSA-fjhj-hvgg-j937` in `go.opentelemetry.io/otel/exporters/otlp/otlptrace`, accepted 2026-12-30 at
  v1.48.0. The two exporters that had the fault, `otlptracehttp` and `otlpmetrichttp`, are fixed in
  v1.48.0. The OSV record gives the base module `otlptrace` no fixed version, but the GitHub advisory
  limits it to versions below 1.3.0, and v1.48.0 of it holds no retry code. govulncheck does not know this
  advisory, so the advisory and the source are the proof here. The entry matches the id and not a version:
  do not go back to v1.47.0 or older while it is here. Review by 2027-03-30, or as soon as the OSV record
  has the upper limit; then remove the entry.

- `github.com/donnyhardyanto/dxlib`: MIT, read from its `LICENSE` file. Recorded because the licence
  lookup the pre-commit scan makes (deps.dev, through osv-scanner) has nothing for a release tagged the
  same day, which refuses the commit that moves the pin.

A project that depends on dxlib_module inherits `GO-2026-5932` through its `go.mod`. It can accept it
the same way, citing this entry or dxlib's, provided its own govulncheck run shows the same: openpgp
not called.

## Compliance and Security

The software bill of materials of every release from v1.73.0 on is committed in `sbom/<tag>/` at the root of
this repository (releases before v1.73.0 have none: the records began with v1.73.0 and were not made for earlier
tags), in two formats from the same syft run: CycloneDX JSON (`<name>-<version>.cdx.json`) and SPDX JSON
(`<name>-<version>.spdx.json`). Beside them are the report of each scanner that ran on the release's tree (grype
on the SBOM, osv-scanner on the source, govulncheck for each Go module, and the repository's own scanners when
it names any), `tools.json` with the scanners' versions and exit statuses, `allowlist-applied.json` with the
accepted findings that applied, and a README.md naming the tag, the commit scanned, the date and the result.
Where the repository's releases allow it, both SBOMs are also attached to the GitHub release.

To run the scan again for a tag: `sbom-record <tag>` from the repository's root. It scans the tag's tree,
writes `sbom/<tag>/` and commits it.

Accepted findings and licences, each with its reason, are in `.dependency-allowlist.json` (`vulnerabilities`,
`licences`, `licence_exceptions`); a scanner's own ignore file (`osv-scanner.toml`, `.grype.yaml`,
`.trivyignore`) holds its entries where one exists.
