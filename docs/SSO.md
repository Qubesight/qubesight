# Single sign-on (SSO): sign in with the organisation's identity provider (OpenID Connect)

**Purpose.** Users sign in through the organisation's existing identity provider (Okta, Microsoft Entra ID, Keycloak ...) without using QubeSight's own password. Password, two-step verification (MFA), **passkey (Touch ID / Face ID)** or security key verification is done
**on the identity provider's own page**; QubeSight only verifies the provider's signed result and never sees the user's password/biometrics. The role comes from the group/role information at the provider.
QubeSight does not bring its own identity provider: it connects to the provider the customer already uses. SSO works **alongside, not instead of,** local accounts. For installs without an identity provider QubeSight has its own two-step verification: [MFA.md](MFA.md).

Screen: **Identity and Access → SSO** (setup guide, copyable values, connection test, trial login, role mapping). The **"Sign in with ..."** button on the login page redirects to the provider when set up; if not set up it shows
the **setup instructions**.

## Flow

```
Browser ──GET /api/v1/auth/oidc/authorize──► QubeSight: generates state + nonce + PKCE, writes to PostgreSQL, gives the browser only a random "binding" cookie ──302──┐
                                                                                                                                                              ▼
                                                                         identity provider (Okta, Entra ID ...): password / MFA / PASSKEY (Touch ID) / security key verification
                                                                                                                                                              │ 302 ?code&state
Browser ◄─ 302 / (SSO session cookie) ◄─ QubeSight: state + binding cookie + single use ► exchanges the code for an ID token with PKCE (server to provider over TLS) ◄──┘
                                          ► verifies signature (JWKS) + issuer + audience + expiry + nonce ► (userinfo if needed) ► group → role ► binds the account ► session
```

There are three separate access paths and all must work:

| Path | What for |
|---|---|
| browser → QubeSight | login page, `.../oidc/authorize`, `.../oidc/callback` |
| browser → identity provider | the provider's login page (MFA/passkey here) |
| **QubeSight server → identity provider** | discovery, signing keys (JWKS), code exchange, userinfo - the control-plane (the container) must be able to resolve and reach the provider's address |

## Setup

> Button and setting names can vary a little with the provider version; what matters is that the values in QubeSight are **exactly** the same as the registration at the provider. The **setup guide** on the SSO tab gives step-by-step instructions for Okta, Microsoft Entra ID, Keycloak and generic OIDC, the copyable redirect address and the recommended role keys.
> The provider-specific steps in the guide were written from the providers' documentation; they have not been tried with real tenants (see "Verification limit").

**1. Application (client).** Create an OIDC application at the provider: type **web**, flow **authorization code**, PKCE (S256) on. Add the address on the SSO tab (`<QubeSight public address>/api/v1/auth/oidc/callback`) **exactly** as the **Redirect URI**. If a client secret is given QubeSight stores it encrypted; a public client with PKCE needs no secret. Scopes: `openid profile email`.

**2. Role information.** Create groups or roles at the provider and assign them to users/groups; write their names **verbatim** into the mapping table in QubeSight. Recommended names (default mapping):

| Group/role at the provider | QubeSight role |
|---|---|
| `qubesight-admins` | admin |
| `qubesight-analysts` | analyst |
| `qubesight-dbas` | dba |
| `qubesight-auditors` | auditor |

If the field name is `groups`, `roles` or `realm_access.roles` it is read automatically; for another field fill in **"Group / role field name"** (a dotted path is supported: `resource_access.qubesight.roles`; the value can be an array, an object - the keys count as roles - or comma-separated text).
If the ID token has no group/e-mail/name, QubeSight reads them from the provider's **userinfo** endpoint.

**3. Provider-specific notes** (details in the guide):

* **Okta:** add a "Groups claim" to the application (Sign On → OpenID Connect ID Token); issuer `https://<organisation>.okta.com` or, on a custom authorisation server, `https://<organisation>.okta.com/oauth2/default`.
* **Microsoft Entra ID:** a single-tenant app registration; issuer `https://login.microsoftonline.com/<tenant-id>/v2.0`. Give roles with "App roles" (`roles` in the ID token); by default the group claim carries group object ids (GUIDs).
* **Keycloak:** issuer `https://<server>/realms/<realm>`; realm roles come in `realm_access.roles`.

**4. In QubeSight** (admin or access_manager; when separation of duties is mandatory the first setup is with access_manager, see below): Identity and Access → SSO →
1. *Identity provider address* (issuer), *Client id*, *The application's public address* ("Use the address in this browser"), and if needed *Client secret* and *Custom CA certificate* (for a provider signed by an internal CA).
2. **Test the connection**: discovery (does the issuer match exactly), PKCE, signing keys, the authorisation endpoint's response (are client_id / redirect address registered) and the token endpoint's acceptance of the client are tested.
3. **SSO enabled** + **Save**. Enabling is not saved until the connection test passes and it requires **at least one active local administrator or access manager (access_manager) account** (the only way to get in if the identity provider is cut off). If the provider address is `http://` and not localhost (only for a closed lab network) you must separately turn on the "Allow plain HTTP provider" option; if signing keys and ID tokens are carried over plain HTTP an attacker on the network can become an administrator.
   **Client secret:** if the provider address or client id changes the stored secret is not sent to the new address and is deleted from the record; if needed re-enter the new secret.
4. **Run a trial login**: signs in with the provider without creating an account or session and shows the fields QubeSight received (user name, e-mail, **which groups/roles came**) and how it interpreted them and the role. This is the cure for "no role" problems.

SSO works alongside local accounts: login with a password continues with a local administrator account, so even if the SSO setting is wrong you do not lock yourself out. While SSO is enabled **the last active local administrator/access manager account cannot be deleted, disabled or have its role lowered** (the only way to get in if the identity provider is cut off). Old accounts of a disabled feature do not count as "active administrators" (e.g. while SSO is off an SSO administrator cannot sign in, so the last local administrator is protected).

## Two-step verification, passkey / Touch ID

With SSO login, password, MFA, passkey and Touch ID verification are done **at the identity provider**; make MFA mandatory with your provider's policy. QubeSight's own two-step verification (TOTP, [MFA.md](MFA.md)) is only for local and LDAP accounts that sign in with a password; SSO accounts trust the provider's verification.

1. **WebAuthn requirement:** browsers run a passkey only over **HTTPS** (a valid certificate) or `http://localhost`, and the passkey is bound to the provider's **domain name**. If your identity provider is published with an IP address or over plain HTTP Touch ID does not appear
   (the SSO tab warns about this if the provider address is a non-localhost `http://`).
2. If there is already an open session at the provider the login completes silently and MFA/passkey is not asked. If you want re-verification on every login turn on the SSO setting **"Ask for re-verification at the identity provider on every login"** (OIDC `prompt=login`).
   **Logout:** logging out of QubeSight does not close the session at the provider. So that on a shared computer the next person does not silently sign in with the same account, the first SSO login after logging out of an SSO session automatically asks for re-verification with `prompt=login` (a cookie lasting 7 days in the browser or deleted on a successful SSO login). To close the provider session too, log out from the provider's own page (notifying the provider of the logout - RP-initiated logout - is not in this version).
3. Publish QubeSight with HTTPS too: the session cookie is marked `Secure`.

## Accounts and roles

* The account is created **automatically** (just-in-time) at first login: source `oidc`, without a password. The identity derives from the **(issuer, sub)** pair: even if the user name changes at the provider the account stays the same. The user name is taken in the order `preferred_username` → `email` → `sub` and adapted to QubeSight's rule.
* **The role is refreshed at every login**: from the group/role mapping; if there is no match the *default role* (analyst/dba/auditor; if empty the login is rejected; admin and access_manager cannot be the default). If several matches give conflicting roles (separation of duties) the **least privileged role** is chosen and an event is recorded; if non-conflicting roles match **the role of the first matching mapping in the list** is given - so **mapping order matters** (the product's recommended order: admin → analyst → dba → auditor; write the mapping of the role you want to take priority at the top). Permissions are merged from all matching mappings of the chosen role (there is no per-database scope: the role sees the data of all monitored databases). When the role changes open sessions are updated too.
* **Fields:** if there is no group or user name field in the ID token **userinfo** is read. If userinfo is needed and cannot be obtained (or belongs to another user) the login is rejected with `provider_error`: otherwise the user would wrongly see "you have no role" or the account would be created permanently with the wrong name. If the provider does not advertise a userinfo endpoint this is not a failure; it continues with the ID token fields. Group names containing hidden/control characters (zero-width, bidirectional override etc.) are **dropped** (so that an "admins" with an invisible character appended does not look like the real "admins" and get matched to another name); these characters are cleaned from the display name and e-mail. At most 5000 groups are read; the first 50 and the total count are written to the audit record, the first 200 are carried in the session (role resolution is done with the whole list).
* **Removing the user from all groups** rejects the login on the next attempt and closes that user's open sessions. A change at the provider does not reach an existing session until the session duration (Identity → Password policy → maximum session duration) ends or an administrator closes the session.
* **An account cannot be taken over:** if the user name the provider reports collides with a local/LDAP account (e.g. `admin`) the login is **rejected** (`username_conflict`, a high-severity audit event); that account does not change at all. If two different SSO users produce the same name after cleaning, the second gets a distinct name.
* The role/scope of an SSO account cannot be changed by hand from the Accounts tab (it comes from the mapping); it has no password and password attempts do **not lock** the account. Disabling the account prevents login and closes its open sessions.
* **Turning SSO off** ends all sessions opened with SSO; it does not touch local sessions. The local login rules (while LDAP is on only admin/access_manager sign in locally) are not affected by SSO.

## Security design

| Threat | Measure |
|---|---|
| Authorisation code theft / injection | PKCE (S256); the verifier is only on the server (PostgreSQL), it never goes to the browser |
| Login CSRF (loading the attacker's code onto the victim) | `state` single-use + a random **binding cookie** given only to the browser (HttpOnly, SameSite=Lax, Secure, only on the `.../oidc` path) |
| ID token tampering / replay | signature (JWKS; rate-limited refresh on an unknown key), `iss`, `aud`/`azp`, `exp` (mandatory), `nbf`/`iat`, **nonce** |
| Provider confusion (mix-up) | the `iss` parameter on return and the `iss` in the ID token must match the issuer the provider **declares** in its discovery document (exactly, including a trailing `/`; for providers such as Auth0) |
| Server-side request forgery (SSRF) / internal network scan | the provider address comes only from the admin setting; the **resolved** address connected to cannot be link-local (169.254.x.x - cloud metadata endpoints -, fe80::), multicast or unspecified; redirects only to the same host and the same scheme; non-JSON response bodies are not reflected to the UI/log; plain `http://` only on localhost or with an explicit choice |
| Leaking a secret to another provider | the stored client secret is used only if the issuer **and** client_id are unchanged; if changed it is carried neither in the connection test nor in the record |
| Silent re-login after logout | logging out of an SSO session asks for `prompt=login` at the next login (even if the provider session stays open) |
| Open redirect | the return path can only be a relative in-app path |
| Leaking of secrets | the client secret is stored encrypted with AES-GCM and returned in no response/audit record; ID/access tokens are not stored and not written to the log |
| Resource consumption | per-client rate limit on unauthenticated endpoints (an IPv6 /64 prefix counts as one client; the counter map is bounded), an upper limit on pending flows (5000) and **50 per client** (if exceeded that client's oldest flow is deleted, the new one is not rejected: a single source cannot block others' login), records are deleted after 10 min; for an unreachable provider the error is cached for 3 s |
| Unexpected token fields | token fields are decoded one by one and tolerantly (e.g. `groups` text or object, fractional `exp`); if a field mandatory for verification has the wrong type the login is rejected (fail closed) |
| Scheme downgrade / fake provider | http endpoints of an https issuer are rejected; the issuer in discovery must match exactly; RS256/ES256 only |
| Multiple copies | flow state is in PostgreSQL: during a patch the return works smoothly between the old/new copy |

The setting is written and the connection test run by **admin** and **access_manager** (the same rule as LDAP); only admin starts the trial login. Read: admin, access_manager, auditor. Every change, test, trial login and login/failure is written to the **self-audit** chain.

**While separation of duties is mandatory (SEC-02 #16):** just as admin cannot create accounts and assign roles, in the SSO setting too admin cannot do the following (the request is rejected with `403` and a reason, recorded as `sso_config_rejected` / `denied`): add a **new or changed** mapping (a different group, role or permissions) that gives the *admin* or *access_manager* role, and change the **provider identity** (issuer, client id, custom CA, plain HTTP approval, user name/group field). Otherwise it could turn an SSO account it audits into an account manager through the mapping and bypass separation of duties. **access_manager** makes these changes. Admin keeps changing everything else (analyst/dba/auditor mappings, default role, timeout, enable/disable, name ...) and can remove a privileged mapping. Privileged mappings saved earlier stay valid: logins and role synchronisation keep working with them. When separation of duties is not mandatory the behaviour does not change.

## Troubleshooting

| Message on the login page (code) | What to do |
|---|---|
| The identity provider reported an error (`provider_error`) | the userinfo endpoint (if needed) and provider logs; **Trial login** shows the error detail (e.g. `userinfo: HTTP 401`); this code also appears if the `iss` parameter on the provider's return does not match the issuer in discovery |
| The identity provider could not be reached (`provider_unreachable`) | access from the control-plane to the provider address, the DNS name, the certificate (**Custom CA certificate** for a custom CA); "Test the connection" on the SSO tab |
| Login session invalid/expired (`state_mismatch`) | the page was opened twice/back button; cookies blocked; **QubeSight was opened with an address different from the public address in the setting** (cookies are per address) |
| Verification could not be completed (`token_exchange_failed`) | is the Redirect URI exactly the same, client id/secret, the application's method (PKCE ↔ Code) |
| The ID token could not be verified (`invalid_id_token`) | issuer exact; clock difference (≤ 2 min tolerance); signature algorithm RS256/ES256 |
| No role assigned (`no_role`) | **Trial login** shows which groups/roles came → write them verbatim into the mapping; check at the provider that the user is assigned to the application/group and that the group/role field is added to the token |
| User name conflict (`username_conflict`) | rename the local/LDAP account with the same name or change the user name at the provider |
| Too many attempts (`rate_limited`) | wait a minute |

## Endpoints

| Endpoint | Authentication | What it does |
|---|---|---|
| `GET /api/v1/auth/sso/status` | none | `{supported, enabled, configured, provider_name}` (narrow status for the login page) |
| `GET /api/v1/auth/oidc/authorize[?return=/path][&probe=1]` | none (`probe=1`: admin session) | 302 to the provider; error/not set up: `/login?sso_error=<code>` |
| `GET /api/v1/auth/oidc/callback` | none (state + binding cookie + PKCE + nonce) | signs in, 302 to the `return` path |
| `GET/PUT /api/v1/assurance/identity/sso` | session (read: admin/access_manager/auditor; write: admin/access_manager - while separation of duties is mandatory privileged mappings and provider identity are locked for admin) | setting |
| `POST /api/v1/assurance/identity/sso/test` | admin, access_manager | connection test (no side effects) |
| `GET /api/v1/assurance/identity/sso/probe?id=` | admin (the one who started it) | trial login result |

The old draft's `POST /api/v1/auth/oidc/callback` endpoint (where the client sends an ID token) was **removed**: the ID token now comes only on the server, from the code exchange.

## Verification limit (honest record)

Tested: the whole flow and negative paths with a fake but standards-compliant OIDC provider (`internal/ssotest`) (Go tests, with real PostgreSQL and the real middleware; including the hardening added in the independent review round - address/redirect rules, groups with hidden characters, flow and rate limits, re-verification after logout, userinfo errors, bilingual error texts, secret carrying and the local emergency account rules), end to end with the **real control-plane binary + a real browser** (redirect to the provider, return, SSO session, errors, trial login, TR/EN, narrow screen),
and with **a real open source OIDC provider** (a temporary, local and lab setup): non-interactive compatibility (strict discovery validation, real RS256 signing keys, authorisation and token endpoints) and the **full login flow** - instead of a browser a script filled in the provider's login forms and gave the returned code to QubeSight's real callback; roles were mapped correctly both from the ID token and from userinfo alone, a user without a role was rejected; with HTTP and TLS (custom CA).
Also the lab control-plane's **own connection test** passed against that provider from inside the container.
**Not tested:** trials with Okta, Microsoft Entra ID and Keycloak on real tenants (the provider-specific steps in the guide were written from the provider documentation; on first setup **Trial login** shows the fields received); a real person's login in a browser and the **passkey / Touch ID (WebAuthn)** step (automation cannot type a password/imitate biometrics); identity provider setups behind a reverse proxy.
Test configuration: `QS_REAL_OIDC_ISSUER=https://login.example.com QS_REAL_OIDC_CLIENT_ID=... go test ./internal/auth -run TestSSOAgainstARealProvider -v` (an optional, non-interactive check against a real provider).
