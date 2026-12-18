# Two-step verification (MFA): built-in TOTP + recovery codes

**Purpose.** To add a second proof beyond the password to the login of accounts that sign in with a password (local and LDAP): the 6-digit code, changing every 30 seconds, in an authenticator app (Google Authenticator, Microsoft Authenticator, Apple Passwords, 1Password, Bitwarden, Authy ...). QubeSight does this **by itself**; no separate identity provider is needed. If the organisation has its own provider (Okta, Entra ID, Keycloak ...), SSO is used and MFA is done there: **SSO accounts are exempt from QubeSight's MFA** (see [SSO.md](SSO.md)).

Default: the feature is **on**, nobody is **forced** (a user adds it to their own account if they want, and whoever adds it is asked for a code at login). The administrator can turn on enforcement for **administrators** or for **everyone**.

## User: setup and login

The shield icon at the bottom of the sidebar → **Account security** (`/account/security`).

1. **Verify your identity.** Enter your password again (so that a stolen session alone cannot add/change MFA).
2. **Scan with the app.** Scan the QR code with the authenticator app (if it does not scan, type the 32-character key with "enter the key manually") and enter the 6-digit code from the app. The secret key is **not saved until this verification**: an unfinished setup does not lock the account.
3. **Store the recovery codes.** The 10 `XXXXX-XXXXX` codes are shown **only once** (copy / download .txt; it cannot be finished without the "I saved them" confirmation). They are the only way to log in when you cannot reach your phone; each is single-use.

Login: username + password → **second step** screen → the code in the app (or **"Use a recovery code"**). When you log in with a recovery code you are redirected to the Account security page and the number of remaining recovery codes is shown.

From the **Account security** page: **change device** (password + a code from the current device/recovery code; the old device and old recovery codes become invalid), **regenerate recovery codes**, **turn off** (password + code; it cannot be turned off if the administrator made it mandatory, the device can be changed).

## Administrator: policy, coverage, reset

**Identity and Access → MFA** (only `admin` changes the policy; the same rule as the password policy/LDAP/SSO settings):

* **Two-step verification on** - the emergency off switch: while off, login is with the password only and users see no setup. The change is written to the audit record.
* **Enforcement:** *Not required* (default) · *Required for administrators* (`admin` and `access_manager`) · *Required for everyone* (all local/LDAP accounts). SSO accounts are not forced at any level.
* **Enforcement also applies to open sessions:** an account without MFA is redirected to the Account security page on the next request and no other page/API opens until the setup is completed (`403 mfa_enrollment_required`); if there is a password-change requirement that is completed first.
* **Self-lockout protection:** if the administrator saving the policy has no MFA on their own account and the policy will apply to them too, the save is **rejected** (`409`); the screen warns in advance (first enable MFA on your own account). An SSO account is exempt so this condition does not bind it.
* **Coverage:** the number of accounts signing in with a password, those with MFA set up (percent), administrator accounts (set up / total), SSO (exempt) and a list of **accounts without MFA** (those required are marked "redirected to setup on the next request"). *Assurance Summary* findings: MFA off, no MFA on administrators, accounts not enrolled.
* **Users tab:** an MFA column (on / none / required, none / SSO) and a **"Reset MFA"** button.

### When the device and recovery codes are lost

**Reset MFA** on the Users tab: the secret key and codes are deleted, **all the account's sessions are closed**, and if the policy requires it the user sets it up again at the next login. This is an account/session management action: if separation of duties is mandatory only `access_manager` can do it, otherwise `admin`; you **cannot reset your own** account here (change/turn off the device from Account security). Audit: `mfa_reset`.

## Security design (invariants)

| Topic | Behaviour |
|---|---|
| Algorithm | RFC 6238: HMAC-SHA1, 6 digits, 30 s; ±1 step (clock drift) is accepted. Verified with the RFC test vectors and a separate generator. |
| Reuse | Only a step **STRICTLY greater than the last accepted step** passes: the same code (shoulder-surfing/replay) cannot be used a second time. The update is a single conditional `UPDATE`; it is atomic across control-plane copies. |
| Secret key | Stored encrypted with AES-256-GCM. Sealing key: derived from **`QUBESIGHT_MFA_KEY`** if defined (at least 16 characters; leading/trailing whitespace is dropped), otherwise from `GUARDIUM_SECRET_KEY`. **If the key or its source changes** the stored secret keys cannot be decrypted: login is rejected with `mfa_unavailable` (fail closed) and users' MFA must be reset; so do not change the source after install. **In production mode (`ENVIRONMENT=production`, `NODE_ENV=production` or `REQUIRE_POSTGRES=true`) if both are undefined a new enrolment is rejected** (`503 mfa_key_not_configured`): an enrolment token sealed with the publicly known development key in the source code would let a stolen session cookie change the device without a password and without a code. `install.sh` and compose already make `GUARDIUM_SECRET_KEY` mandatory. **On an old install that never carried `GUARDIUM_SECRET_KEY`** (e.g. the lab stack) do not add it afterwards: LDAP/SMTP/Guardium passwords sealed with that key would become undecryptable and if the patch is rolled back the old version could not read them. Instead only add `QUBESIGHT_MFA_KEY=<random 32+ characters>` to the control-plane's environment (`openssl rand -hex 32`; not needed on the worker; the old version ignores the variable, rollback is safe). |
| Recovery codes | 10 codes from a 30-symbol unambiguous alphabet (no 0/O, 1/I/L, U; ≈49 bits); only their **keyed digest** (HMAC-SHA256, bound to the user) is stored; single-use; regeneration invalidates the old ones. |
| Second-step token | When the password is verified the server produces a single-use `mfa_token` (**only its SHA-256 digest** is stored): 5 min lifetime, 5 code attempts per token, at most 3 pending tokens per user (when a new one comes the oldest is deleted). The session/cookie is **not issued until the second step is finished**. When the account's **password is changed or reset** the pending tokens are deleted (a login opened with the old password cannot be completed with a code after the administrator's reset); the "change password" snapshot in the token cannot clear a flag set later. |
| Lockout | Wrong codes are written to the **same counter** as password failures; the password-step counter is not reset on a login waiting for the second step. **The attempt is reserved atomically BEFORE the code is evaluated** (token attempt and account counter in a single conditional `UPDATE`; a single lock in memory mode): even if hundreds of concurrent requests are sent with the same token or with several tokens and copies, the number of guesses evaluated cannot exceed the attempt budget (5 per token, the threshold per account). In the password step verification is serialised per account and the failure is incremented atomically (no lost update). The threshold for the second step is **at most 10** (even if the password policy allows 50); if lockout is off in the policy (0) 10 attempts / 30 min still applies. A correct code gives the attempt back (success is not counted as a failure; the account is not locked even if the threshold is reached exactly with this correct attempt); a server failure (database/key) does not burn an attempt. A locked account gets `423 account_locked` + `Retry-After`. |
| Re-authentication | Set up / change device / turn off / regenerate recovery codes operations ask for the password; if MFA is already on, additionally the current code (or a recovery code). Error responses are **400** (the UI's common request layer logs the session out on every 401; a mistyped password must not drop the session). |
| Enrolment token | Stateless, sealed with AES-GCM, 10 min lifetime and bound to the "enrolment generation": the same token cannot be confirmed twice; after an enrolment changed elsewhere the old token is invalid. |
| Source of "does it have MFA?" | **The database.** A stale cache on another copy cannot make a disabled/reset account skip the second step. If the state cannot be read login is **rejected** (`mfa_unavailable`, `mfa_unavailable` audit event). In a transient database failure **the policy does not loosen**: a setting that cannot be read is not cached as "none", the last known value continues; the enrolment-gate decision of an open session is kept during the failure, a new session with no decision yet starts closed (fail closed). |
| Sessions | **Changing the device and turning off close the account's other sessions** (the session doing the action stays open; as with a password change): the old sessions of a lost or compromised device die. Reset closes all sessions. With multiple control-plane copies (during a patch) a session closed on another copy dies in the memory cache on the first request after **one minute** at the latest (the session's database row is refreshed every minute while checking the row still exists). |
| Policy save | The administrator account saving the policy is read from its source: an SSO administrator is exempt and does not count as "locking themselves out". |
| Public endpoints | Only `POST /api/v1/auth/login` and `POST /api/v1/auth/mfa/verify` are called without a session; the other MFA endpoints require a session. |

Audit records: `mfa_challenge_issued`, `mfa_enroll_started`, `mfa_enrolled`, `mfa_disabled`, `mfa_recovery_code_used`, `mfa_recovery_codes_regenerated`, `mfa_unavailable`, failed attempts (`mfa_enroll_failed`, `mfa_disable_failed`, `login_failed` + `mfa_invalid_code`/`mfa_challenge_expired`), lockout (`account_locked`), administration: `mfa_policy_changed`, `mfa_reset`. The enrolment, device change, turn off and recovery code regeneration events carry the **request context** (IP, browser, request id) and the **factor** used in verification (`factor`: `totp` | `recovery`); when a recovery code is used in re-verification (`purpose: reauthentication`) a separate event is also written; the device change/turn off events state with `other_sessions_revoked` that the other sessions were closed. The trail of an account takeover (who, from where, with which factor, which device they added) can thus be followed.

## Endpoints

Login: `POST /api/v1/auth/login` → on an account with MFA on **`401 {"error":"mfa_required","mfa_token":"mc_...","expires_in":300,"methods":["totp","recovery"]}`** (no session/cookie; not 2xx, so an old client does not count it as "logged in" without a session) → `POST /api/v1/auth/mfa/verify {"mfa_token","code"}` → on success the normal login response (`mfa_method`, `recovery_codes_remaining` if logged in with a recovery code, `mfa_enrollment_required` if enrolment is mandatory). Error codes: `mfa_invalid_code`, `mfa_challenge_expired`, `mfa_unavailable`, `account_locked` (423), `account_disabled`, `directory_unavailable`.

| Endpoint | What it does |
|---|---|
| `GET /api/v1/auth/mfa/status` | is the policy on, the level, is it mandatory for this account, is it exempt (SSO), is it enrolled, remaining recovery codes |
| `POST /api/v1/auth/mfa/enroll/begin` `{password[,code]}` | secret key + `otpauth://` address + enrolment token (nothing is persisted) |
| `POST /api/v1/auth/mfa/enroll/confirm` `{enroll_token,code}` | verifies the first code, completes the enrolment, returns the recovery codes **once** |
| `POST /api/v1/auth/mfa/disable` `{password,code}` | turns MFA off (`409 mfa_required_for_account` if mandatory) |
| `POST /api/v1/auth/mfa/recovery-codes` `{password,code}` | new recovery codes (only in this response) |
| `GET/PUT /api/v1/assurance/identity/mfa-policy` | policy + coverage (readers: admin, access_manager, auditor; writer: admin) |
| `POST /api/v1/assurance/users/{id}/reset-mfa` | resets another account's MFA (IAM write permission) |

`QUBESIGHT_MFA_ISSUER` (at most 64 characters; default `QubeSight`) changes the provider name shown in the app: to tell several installs with the same username apart.

## Automation and API accounts

Scripts/integrations that call `POST /auth/login` with a password + username **now ask for the second step if MFA is on** for the account (`401 mfa_required`). The *Required for everyone* level also covers such accounts. Options: leave MFA on in a separate account for automation and generate TOTP in the script (the secret key is shown at setup), or keep enforcement at the "administrators" level and give the automation account a non-administrator role. If the organisation uses SSO, human users sign in with SSO and this restriction does not concern them.

## Rollback and emergency

* **If the patch is rolled back** (2.0.8 and earlier do not know MFA): since the schema expansion only adds, the old version works with the new schema, but **the second step is NOT asked** (security drops); MFA data is not deleted, it applies again when rolled forward.
* **Turning MFA off for everyone (emergency):** with database access `UPDATE system_settings SET value = '{"enabled":false,"required":"none"}' WHERE key = 'mfa_policy';` (policy cache ≈10 s). If there is no row the default applies (on, not mandatory).
* **If all administrators lost their device** (nobody is left to reset from the UI): `UPDATE auth_users SET mfa_enabled = FALSE, mfa_secret_enc = '', mfa_last_step = 0, mfa_enrolled_at = NULL WHERE LOWER(username) = LOWER('<account>'); DELETE FROM auth_mfa_recovery_codes WHERE user_id = (SELECT id FROM auth_users WHERE LOWER(username) = LOWER('<account>'));` The account logs in without MFA at the next login (if the policy is mandatory it sets it up again).
* **Key loss/change** (`QUBESIGHT_MFA_KEY`, if not defined `GUARDIUM_SECRET_KEY`) also affects MFA (table above); back the key up together with the `.env`/environment file.

## Verification limit

Verified: RFC 6238 vectors; enrolment/login/recovery/device change/turn off flows (memory and PostgreSQL, two control-plane copies, `-race`); reuse and concurrent verification; lockout and token limits; HTTP behaviour of the policy and enrolment gate through the real middleware; role matrix; UI: with a real browser (TR/EN, desktop and 390 px) the enrolment wizard, second step, login with a recovery code, device change, turn off, policy, enrolment gate, Users tab, reset (`ui/scripts/mfa-ui-smoke.cjs`; an independent TOTP generator in the script as the authenticator).

**Independent security review (EE-15).** A separate read-only agent reviewed the code; the findings were reproduced and fixed: exceeding the second-step attempt limit under concurrency ("check, then count": with hundreds of parallel requests 6-83 guesses were evaluated per token instead of 5) → atomic reservation; a token that stayed alive across a password change; gaps in audit trails; the development key; session revocation across copies; an SSO administrator being unable to save a mandatory policy; the policy/gate loosening on a transient failure. For each fix there is a test that FAILS when the fix is reverted (20 mutations tried, 20 caught; the concurrency tests also run with a real PostgreSQL and two copies). When the lab configuration was checked before delivery one more gap was found: the lab control-plane is in production mode (`REQUIRE_POSTGRES=true`) and does not carry `GUARDIUM_SECRET_KEY`; once the patch was installed the first MFA enrolment would have been rejected with "no key". The fix is the separate `QUBESIGHT_MFA_KEY` tied only to MFA (table above; 8 of 8 mutations caught).

**Known limits (accepted, documented):** (1) Someone with IAM write permission can reset an administrator's password and MFA; there is no dual approval/notification (password reset was already like this; if separation of duties is mandatory only `access_manager`). (2) Someone who knows the password can squeeze out the victim's pending second-step tokens with 3 new logins (denial of service only; someone who knows the password could also change the password). (3) Password verification is **serialised per account** (parallel logins to the same account go one after another, ≈ one bcrypt duration): this also closes the old "check, then count" window in the password step (hundreds of concurrent wrong passwords can no longer be evaluated beyond the threshold); correct parallel logins do not lock the account. With multiple control-plane copies each copy keeps its own queue: there are at most as many parallel evaluations as copies.

**Not tried:** scanning the QR with a real phone app's camera; the second step end to end with a real LDAP directory account; a real SSO provider (that SSO accounts are exempt from MFA was verified with unit and HTTP tests).
