# User management: the standard for a service

How a service gets its users, organizations, roles, privileges, sign-in and menu from this module. The example service in
[`module/self/example_service_pg_test.go`](../module/self/example_service_pg_test.go) follows the steps of part 5 and runs
in the tests. The [README](../README.md) has the details of each package.

1. [The model](#1-the-model)
2. [The ways to sign in](#2-the-ways-to-sign-in)
3. [How a request is checked](#3-how-a-request-is-checked)
4. [The rules that a service switches on](#4-the-rules-that-a-service-switches-on)
5. [Start a new service](#5-start-a-new-service)
6. [Move a service that has its own user tables](#6-move-a-service-that-has-its-own-user-tables)
7. [What the module does not do](#7-what-the-module-does-not-do)
8. [The menu of a user](#8-the-menu-of-a-user)

## 1. The model

The tables are in the database schema `user_management`. `PostgreSQLSchema` makes them, and they are the same in every
service (`module/user_management/user_management_schema_postgresql.sql`). A service puts its own tables in its own schema.

```mermaid
erDiagram
    organization |o--o{ organization : "parent_id"
    user ||--o{ user_password : "newest row is the password"
    user ||--o{ user_organization_membership : ""
    organization ||--o{ user_organization_membership : ""
    user ||--o{ user_role_membership : ""
    organization ||--o{ user_role_membership : ""
    role ||--o{ user_role_membership : ""
    organization ||--o{ organization_role : ""
    role ||--o{ organization_role : ""
    role ||--o{ role_privilege : ""
    privilege ||--o{ role_privilege : ""
    privilege |o--o{ menu_item : "shows the item"
    menu_item |o--o{ menu_item : "parent_id"
    user ||--o{ user_identity : ""
    user_identity_provider ||--o{ user_identity : ""
    user_role_membership ||--o| own_place_table : "a table of the service"
```

| Thing | What it is |
| --- | --- |
| User | A person or a program with a `loginid`. The status is `ACTIVE`, `SUSPENDED` or `DELETED`. |
| Organization | A tree of organizations. The one with the id 1 is the root: its members reach every organization. |
| Role | A set of privileges. A user has a role in an organization. |
| Privilege | The right to do one thing, with a `nameid`. `EVERYTHING` stands for all privileges in the table. |
| Session | A record in the session store (Valkey), not in the database. It has the user, the organization of the sign-in, the privileges and the menu. |

- **One or many organizations for a user**: `UserOrganizationMembershipType`. The default is many.
- **The rights of a user** are the privileges of all roles of the user in all organizations together. The organization of the
  sign-in does not limit them (`RegenerateSessionObject`, `module/self/self.go`).
- **A deleted role** gives no right.

**App.** The module has no table and no column for an app. Put the name of the app in front of each privilege:
`app-a.job.create`. A role counts for one app because all its privileges have the name of this app in front. Use small
letters.

**Department, area, level.** They are not in the module. A service that limits a role to a place has its own table for it:

    CREATE TABLE app_a.role_place (
        user_role_membership_id bigint PRIMARY KEY REFERENCES user_management.user_role_membership (id) ON DELETE CASCADE,
        place                   text   NOT NULL
    )

- `OnUserRoleMembershipAfterCreate` (`module/user_management/user_management_base.go`) fills it, in the transaction that
  gives the role. It runs in `UserRoleMembershipCreate`, `UserCreate`, `UserCreateV2`, `UserCreateWithoutPassword` and, for
  each line of the file, `UserCreateBulk`. There it gets the request of the upload and not the columns of the line, so it
  can only set one place for the whole file. A missing row must mean "no place".
- **The service must check the place itself.** The module checks only that the user has the privilege. Take the memberships
  whose role has the privilege of the endpoint, and compare the places of these only. If not, a role for one place also
  works in the place of another role. The query `examplePlaceAllowed` of the example does this.

## 2. The ways to sign in

Code: `module/self/self.go`, `module/session/session.go`, and the package of each way.

**The standard is the password sign-in of `module/self`.** It is the only one whose session has the menu and is checked by
the privilege check of the module. The other ways are an addition.

| Way | Package | Use it |
| --- | --- | --- |
| Password | `module/self` | The standard for a service with roles, privileges and a menu. |
| Passkey | `module/passkey` | For a sign-in without a password, with the fingerprint, face or PIN of the device. |
| Google | `module/oidc_sign_in` | When the users have an account at Google. |
| Microsoft 365 | `module/oidc_sign_in`, `Config.Microsoft` | When the users are in one Microsoft tenant. |
| Password, Argon2id and transit key | `module/password` | Beside a passkey or a provider, on the same sessions. |

There are two kinds of session, and they do not know each other:

| | `module/self` | `module/session` |
| --- | --- | --- |
| Used by | `SelfLogin...` | `module/passkey`, `module/oidc_sign_in`, `module/password` |
| The client sends | the header `Authorization: Bearer <session key>` | a cookie |
| Rights and menu | filled by the module | the service fills in roles and permissions in `Accounts.LoginProfile`; there is no menu |
| Check of the privilege | `MiddlewareUserLoggedAndPrivilegeCheck` | the service writes it |

So today a service that signs users in with a passkey, Google or Microsoft 365 writes its own privilege check and its own
menu.

- The passwords of `module/self` (`user_management.user_password`) and of `module/password` (a table of the service) are two
  stores. A password in one does not work in the other.
- `SelfLoginV2`, `SelfPasswordChangeV2` and `UserCreateV2` read the password as a plain parameter: on a JSON endpoint, use
  TLS. `SelfLoginCaptchaV3` does so too, and works only on an endpoint whose type decrypts the request and gives the captcha.
- `SelfLogin`, `SelfLoginCaptcha` and `SelfLoginCaptchaV2` take an encrypted message, and need `PreKeyRedis` and the two
  functions `api.OnE2EEPrekeyUnPack` and `api.OnE2EEPrekeyPack`. `UserCreate` and `SelfPasswordChange` need `PreKeyRedis` too.
- For Google and Microsoft 365, make the user with `UserCreateWithoutPassword`: the first sign-in then links the user by the
  email address. A user who has a password gets the link from an administrator, with `UserIdentityCreate`;
  `UserIdentitySoftDelete` removes it (`module/user_management/user_management_user_identity.go`). The README has the rules,
  in "Users who sign in with a provider".
- A user without an organization cannot sign in with `module/self`: 401. A user without a `fullname` gets a session, and
  each request with it is answered 401.

## 3. How a request is checked

`MiddlewareUserLoggedAndPrivilegeCheck` (`module/self/self.go`) does this for each endpoint that has it:

| Step | Check | When it is not so |
| --- | --- | --- |
| 1 | The header has a session key | 401 |
| 2 | The session is in the store. Its lifetime starts again. | 401; 503 `SESSION_REFRESH_FAILED` when the store does not answer |
| 3 | The rights and the password did not change since the session was made. If the rights did, the user, the organization, the rights and the menu are read again. | 401 `SESSION_EXPIRED` after a new password; 403 `USER_SUSPENDED` or `ORGANIZATION_DELETED`; 503 when they cannot be read |
| 4 | The organization is not suspended, or the endpoint only reads | 403 `ORGANIZATION_SUSPENDED` |
| 5 | The user does not have to change the password, or the endpoint has no privilege. Only with `RefuseUntilPasswordChanged` (part 4). | 403 `PASSWORD_CHANGE_REQUIRED`; 503 `SESSION_REFRESH_FAILED` when the user's row does not say it |
| 6 | The system is not in maintenance, or the user has `GLOBAL.SET_MAINTENANCE_MODE` | 503 `SYSTEM_UNDER_MAINTENANCE` |
| 7 | The user has one of the privileges of the endpoint. One is enough. | 403 |
| 8 | The record is in the place of the user | The service checks this in its handler |

- **An endpoint with this check and without a privilege is open for each signed-in user. This is the design.** Use it for
  the own profile and the sign-out. A service that wants to refuse it checks its own list of endpoints at its start.
- **An endpoint without this check is open for everyone**, also when it has privileges: they stop no request without the middleware. Give a
  sign-in endpoint no privilege: a user without it then gets 403 there.
- **A suspended organization can only read.** Step 4 knows a privilege that reads by the last part of its name, after the
  last dot. In small letters this part is `read`, `list` or `download`, or starts with `read_by_`: `app-a.job.read` reads,
  and `app-a.message.mark_as_read` and `app-a.job.report_download` do not. In capitals it is enough that the part ends in
  `LIST`, `READ` or `DOWNLOAD`, or starts with `READ_BY_`. One such privilege is enough for the endpoint. An endpoint
  without a privilege stays open for them, also when it writes.
- **A new password ends the other sessions of `module/self` of the user**, with 401 at their next request. After
  `SelfPasswordChange` and `SelfPasswordChangeV2` the session that made the change goes on. `UserResetPassword` ends all of
  them. It ends no session of `module/session`: a service that has these too calls `RevokeAll` of its `session.Store` with
  the `uid` of the user.
- **The organization of a record**: only the organization handlers compare it with the organization of the caller. The
  handlers for users, roles and privileges reach every row, so give their privileges to administrators only.

## 4. The rules that a service switches on

Code: `module/self/self.go`, `module/self/rate_limit_key.go`, and in `module/user_management` the files
`user_management_base.go` (the settings), `user_management_grant_guard.go` and `user_management_user.go`.

| Rule | Where | Without it |
| --- | --- | --- |
| The check of session and privilege | `MiddlewareUserLoggedAndPrivilegeCheck` in the middlewares of the endpoint | The endpoint is open for everyone. |
| A privilege for each endpoint that is not for all | `Privileges` of the endpoint | It is open for each signed-in user. |
| A caller gives only the rights that the caller has | `CallerMustHoldGivenPrivileges = true` | A user who can give roles can give each right, also `EVERYTHING`. A user who can add sign-in links can link an own account to an administrator. |
| The last administrator stays | `ProtectedRoleNameIds` | The last user of the role can lose it, and nobody manages the service. |
| A limit on the sign-in | `MiddlewareRequestRateLimitCheck` and a rate limit group on the sign-in endpoints, and the limiter of step 1 of part 5 | A password can be tried without a limit: `module/self` locks no account. With the middleware and the group, but a limiter that is not started, each sign-in stops with an error. |
| The address of the proxy | `system.rate_limit.trusted_proxies` | Behind a proxy all users share one limit. |
| Rules for a new password | `OnUserFormatPasswordValidation` | Each password is accepted. |
| The new password goes to the user | `OnUserResetPassword`; `OnUserAfterCreate` for `UserCreateBulk`, where its request is nil | Nobody knows the password that the module made. After `UserCreateWithoutPassword` there is none: `OnUserAfterCreate` then gets an empty text, and must not send it. |
| The user changes a password that the module made | `RefuseUntilPasswordChanged = true` in `DxmSelf`, and an endpoint without a privilege for the password change | The user works on with it, unless the client looks at `must_change_password`. With the setting and a privilege on the password change, the user cannot get out. |
| The global store | `GlobalStoreRedis` of `DxmSelf` | Each sign-in and each request of a signed-in user stops with an error. |
| The names of the maintenance mode | The four `...GlobalStoreSystem...` fields of `DxmSelf` | They are empty in `ModuleSelf`. The normal mode then reads as maintenance once a mode is set. |
| No answer when the mode is not known | `RefuseWhenSystemModeUnknown = true` | Requests go on during maintenance when the global store does not answer. |

## 5. Start a new service

Code: `module/self/example_service_pg_test.go` does these steps, with a map in memory in place of Valkey. The
functions are in `module/user_management`: `user_management_base.go`, `user_management_schema.go`,
`user_management_menu_item.go`, `user_management_role_privilege.go`, `user_management_user.go`,
`user_management_user_role_membership.go` and `user_management_startup.go`.

1. **Configuration.** Load the configuration `system` with `sessions.session_ttl_in_seconds`. Connect the database. Put the
   key for the passwords in `secure_memory`. Connect the stores: `SessionRedis` of `ModuleUserManagement` for the sessions,
   `GlobalStoreRedis` of `DxmSelf` for the maintenance mode, and `PreKeyRedis` for the encrypted messages of part 2. Start
   the rate limiter: `endpoint_rate_limiter.Manager.Init` of dxlib, with its store and the number of attempts. The number 0
   means no limit.
2. **Settings, then `Init`.** Set the fields of `ModuleUserManagement` and `DxmSelf` of part 4, then call `Init` of both.
   `UserOrganizationMembershipType` must be set before. `Init` of `ModuleUserManagement` takes the `EncryptionKeyDef` with the
   name of the key of step 1. With nil, the service has no passwords.
3. **Tables.** Run the text of `PostgreSQLSchema()` in one transaction, then the tables of the service. `Init`
   does not run it. `general.RunSchemaChanges` can run both, from files of the service (README, "Run the schema changes").
4. **The root organization first**, so that it gets the id 1.
5. **Privileges and menu.** Call `MenuSynchronize` at each start with the list of the service. Put `EVERYTHING` and
   `GLOBAL.SET_MAINTENANCE_MODE` in the list. A privilege that is not in the table is refused for everyone, also for a user
   with `EVERYTHING`.
6. **Roles and the first superadmin.**
   - Make the role with `EVERYTHING`. `MenuSynchronize` gives no privilege to a role; `RolePrivilegeTxInsert` or SQL does.
   - Make the user with the `loginid` `superadmin`, a `fullname`, an organization and this role.
   - Set the vault of the app (`app.App.InitVault`), then call `AutoCreateUserSuperAdminPasswordIfNotExist`. It takes
     `SUPERADMIN_INITIAL_PASSWORD` from the vault. When the vault does not give one, it asks for a password on the terminal.
     A user with a password keeps it.
7. **Endpoints.** Give each one the middleware and its privilege. The change of the own password has the middleware and no
   privilege (`RefuseUntilPasswordChanged`, part 4). The sign-in has `MiddlewareRequestRateLimitCheck`
   and the name of a rate limit group in place of these. The limit counts each request of an address, also a good sign-in,
   and then answers 429.
8. **Start, sign in as superadmin, and make the users** (`UserCreateV2`, or `UserCreateWithoutPassword` for a user of
   Google or Microsoft 365). A role that `UserRoleMembershipCreate` gives must be a role of the organization: a row in
   `organization_role`. The functions that make a user do not ask for this row.

## 6. Move a service that has its own user tables

Code: `module/user_management/user_management_schema_postgresql.sql` (tables and what they refuse),
`module/user_management/user_management_user.go` (passwords), `module/self/self.go` (`OnAuthenticateUser`).

1. **Look for a schema `user_management` that exists.** The text of `PostgreSQLSchema` leaves its tables as they are, so
   rename the old schema first. Keep it, with its rows, until step 8.
2. **Make the new tables** and the root organization (steps 1 to 4 of part 5). It gets the id 1.
3. **Copy the rows** in this order: organizations, users, roles, privileges, then the links. Keep the `uid` when other tables
   use it. When you keep the `id` too, set the counter of the `id` column past the highest one, because PostgreSQL does not
   do this for an `id` that a row brings.
   - The old organization with the id 1 needs another `id`, also in each row that names it, unless it is the root of all
     organizations: then it takes the place of the one of step 2. The members of the id 1 reach every organization.
4. **Correct what the database refuses**: a double `uid`, `loginid`, `identity_number`, role `nameid` or name, privilege
   `nameid`, organization code or name, or link; a status other than the three; a link to a row that is not
   there; and an empty value in a column with `NOT NULL`, for example the `type` of an organization.
5. **Passwords.** The module reads only its own form of a hash, encrypted in `user_password`. An old hash does not work
   there. Choose one:
   - `OnAuthenticateUser` of `DxmSelf` checks the old hash. The user must still have a row, the status `ACTIVE` and an
     organization in the new tables. `SelfPasswordChange` does not know the old hash and refuses the old password.
   - Give each user a new password with `UserResetPassword`.
6. **Names.** Give each privilege the name of the app in front, and change the endpoints in the same release.
7. **Departments and areas** go to a table of the service (part 1).
8. **Point the tables of the service** at the new users, then take the old tables away. Make a backup before it.
9. All users sign in again: old sessions are not read.

## 7. What the module does not do

Code: `module/self/self.go`, `module/account_lockout`, and in `module/user_management` the files
`user_management_role_privilege.go`, `user_management_privilege_version.go` and `user_management_menu_item.go`.

- It has no app, department, area or level, and it checks no place (part 1).
- It gives no menu and no privilege check to a sign-in with a passkey, Google or Microsoft 365 (part 2).
- It does not stop a service that has an endpoint without a privilege (part 3).
- `Init` does not run the SQL text (part 5, step 3), and the module does not change the tables of an older service.
- `module/self` locks no account after wrong passwords. `module/account_lockout` can; the service calls it.
- The sessions of `module/self` have no last moment: each request starts the lifetime again.
- `module/self` does not know which password an `OnAuthenticateUser` of the service checked, so a sign-in at the same time
  as a password change can get a session with the old password. A service that calls `TxUserPasswordCreate` for an existing
  user calls `RaiseUserPrivilegeVersion` too, or the sessions with the old password go on.
- It has no handler of its own that takes a privilege away from a role, gives a role to an organization, or adds an
  organization to a user. The functions of the tables can, for example `RolePrivilege.RequestHardDelete`, but they skip the
  checks of part 4 and tell no live session. A service that uses them, or writes the tables itself, calls
  `RaisePrivilegeVersionForRole` or `RaiseUserPrivilegeVersion`, or live sessions keep the old rights.
- The SQL text, the changes of the menu, and the handlers that add and remove a sign-in link are for PostgreSQL only.

## 8. The menu of a user

Code: `fetchMenuTree` and `buildMenu` in `module/self/self.go`, and `module/user_management/user_management_menu_item.go`.

The menu decides only what is shown. **It protects nothing: the privilege of the endpoint does** (part 3).

| Question | Answer |
| --- | --- |
| Where is it | One tree in `menu_item`. The session has the part for its user in `menu_tree_root`, and the sign-in answers with it. |
| How is it filled | The service has a list in its code and calls `MenuSynchronize` at its start. A menu page can use `MenuItemCreate`, `MenuItemEdit`, `MenuItemMove`, `MenuItemDelete` and `MenuItemList`. The list wins at the next start. |
| Who sees an item | A user who has the privilege of the item, or who sees an item below it. An item without a privilege is a group. |
| How does it follow the app | By the name in front of the privilege. A user with only `app-a.` privileges sees no item of `app-b`. |
| How does it follow the department | It does not. The menu shows an item when a role has the privilege, in each place. The service checks the place at the request. |
| When does it change | At the next sign-in, or when the rights of the user change. A change of the menu alone reloads no session. |
| Which order | `item_index`, then `id`, at each level. |
