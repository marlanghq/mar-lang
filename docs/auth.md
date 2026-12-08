# Authentication & Authorization

How authentication works in Mar: **passwordless email codes**. The user receives a one-time code by email, types it back, and gets a session.

This is the reference for the `Auth.*` surface. For the language-level overview of services, pages, and the error model, see [`mar.md`](./mar.md).

## 1. Goals & non-goals

### Goals

- **Passwordless by default.** Email + 6-digit code. No password storage, no password reset flow, no "forgot password" page.
- **User owns the UI.** The framework provides handlers, not pages. Users compose their own sign-in / verify / logged-in pages with the regular `Page.*` MVU pattern. Mar must not ship a default login page.
- **One configuration, two clients.** Same backend serves the browser frontend and the iOS app (the latter via Bearer tokens instead of cookies).
- **Type-safe end to end.** The `User` record type is whatever the user defines; `Auth.protect` and `Page.protected` thread that exact type through to handlers and pages.
- **Drop-in.** Adding auth to an existing project is one `Auth.config` call plus `Auth.protect` around the services that need a signed-in user.
- **Safe defaults.** Constant-time comparisons, hashed codes/tokens at rest, rate-limited request endpoints, no email enumeration through error messages, opaque session cookies (HttpOnly + SameSite + Secure when HTTPS).

### Non-goals (for v1)

- Password authentication. Code is structured to allow it later, but the v1 surface is email-code only.
- OAuth / SSO (Google, GitHub, Apple, etc.).
- WebAuthn / passkeys.
- Multi-factor (the email code IS the factor).
- Account self-service: change email, delete account, merge accounts.
- Multi-tenant scoping: the spec assumes a single user pool.
- Granular permissions / capabilities. Authorization in v1 is per service: a signed-in user, a role, and rules about the row a request touches (section 6.3).

## 2. Mental model

Auth in Mar is structured as a **library**, not a code generator. Phoenix's `mix phx.gen.auth` writes ~2k lines of code into your project that you then own and edit. Mar's `Auth.config` returns a value that captures every decision; the framework owns the wiring.

This trades flexibility for cohesion:

- you can't easily replace half of the flow with custom code
- in exchange, the typing is tight (the `Auth User` value carries the user record's row type), the surface is small, and updates to the framework don't require code migrations in user projects

The model has four parts:

1. **`Auth.config`**: declarative description of how authentication works for this app: which entity holds users, how to identify them (which field is the email), how long sessions live, how to deliver the code.
2. **Auto-managed entities**: `auth_codes` and `auth_sessions`. Created and migrated by the runtime. The user never queries them directly.
3. **Server primitives**: `Auth.protect` wraps a service's handler and injects the signed-in user; `Auth.requireRole`, `Auth.authorize` and `Auth.requireOwner` add authorization gates to it; the `/_auth/*` endpoints are auto-registered; `Page.protected` gates a page.
4. **Frontend primitives**: `Auth.requestCode`, `Auth.verifyCode`, `Auth.logout`, `Auth.me`. Plain `Cmd` values the user wires into their `update` like any other backend call.

The sign-in page is just a normal page. The verify page is just a normal page. They are the user's UX; the framework is what their messages talk to.

## 3. The login flow, end to end

To anchor the API design, here is the entire flow with no code, just labelled steps. Every API decision below answers a question raised by one of these steps.

```
┌──────────┐                          ┌──────────────┐                    ┌───────────┐
│  User    │                          │  Mar app     │                    │  SMTP     │
│ browser  │                          │  (server)    │                    │  server   │
└────┬─────┘                          └──────┬───────┘                    └─────┬─────┘
     │                                       │                                  │
     │ 1. POST /_auth/request-code           │                                  │
     │    { email }                          │                                  │
     ├──────────────────────────────────────▶│                                  │
     │                                       │                                  │
     │                          2. charge the address's code budget             │
     │                          3. lookup or upsert user                        │
     │                          4. generate 6-digit code                        │
     │                                       │                                  │
     │                                       │ 5. send email                    │
     │                                       ├─────────────────────────────────▶│
     │                                       │                                  │
     │                          6. once it is out: INSERT auth_codes            │
     │                             (hash(code), email, exp)                     │
     │                                       │                                  │
     │ 7. 200 OK { ok: true }                │                                  │
     │◀──────────────────────────────────────┤                                  │
     │                                       │                                  │
     │ 8. user reads email, types 6-digit code into the user-built page         │
     │                                       │                                  │
     │ 9. POST /_auth/verify-code            │                                  │
     │    { email, code }                    │                                  │
     ├──────────────────────────────────────▶│                                  │
     │                                       │                                  │
     │                         10. count one guess on the newest live code      │
     │                             (one UPDATE, before any compare)             │
     │                         11. constant-time compare hash(code)             │
     │                         12. on success:                                  │
     │                              - DELETE the code                           │
     │                              - generate session token                    │
     │                              - INSERT auth_sessions(hash(token), ...)    │
     │                              - Set-Cookie + X-Mar-Auth-Token header      │
     │                         13. on failure: the guess is already counted     │
     │                                       │                                  │
     │ 14. 200 OK { user: {...} }            │                                  │
     │     Set-Cookie: mar_session=...       │                                  │
     │◀──────────────────────────────────────┤                                  │
     │                                       │                                  │
     │ 15. subsequent requests carry cookie/header → middleware loads user     │
```

## 4. Configuration

### 4.1 `Auth.config`

The single declaration that defines authentication for an app: five fields, and two optional ones (`role`, `signInPage`):

```elm
authConfig : Auth User
authConfig =
    Auth.config
        { entity          = users
        , identify        = \u -> u.email
        , email           = { from = "noreply@example.com", subject = "Your sign-in code" }
        , signup          = \email -> { email = email, name = "", role = Member }
        , sessionDuration = Time.days 30
        }
```

**Type:**

```elm
config :
    { entity          : Entity user
    , identify        : user -> String
    , email           : { from : String, subject : String }
    , signup          : String -> userExceptId
    , sessionDuration : Duration
    , role            : user -> role    -- optional (section 6.3)
    , signInPage      : Page            -- optional (section 7.2)
    }
    -> Auth user

type Auth user   -- opaque
```

Field by field:

- **`entity`**: the user table. Row type must contain at least `{ id : a.id, email : String }` (Mar's row polymorphism enforces this).
- **`identify`**: projects the email out of the user record. Always `user -> String`.
  Addresses are compared without the case of the letters A to Z and without the whitespace around them (spaces, tabs, line breaks), on both sides: a row your app saved as `Dana@Corp.com` or as `dana@corp.com` followed by a line break (an invite, say) is the account someone typing `dana@corp.com` signs in to. Other characters are compared as they are (`É` is not `é`, and a no-break space around an address is not whitespace here); an address typed at sign-in has to be ASCII anyway.
  The database holds one row per address under that same rule (see §5.3). Writing an address another row already signs in with, in any case (`Dana@corp.com` next to `dana@corp.com`), fails the same way an identical address does, so no row can take over another row's sign-in.
- **`email`**: sender address and subject line of the code email. The body is fixed by the framework (see §4.2).
- **`signup`**: called when `request-code` arrives for an email not in the table. Returns the user record minus `id` (which the entity assigns). The framework persists it via `Repo.create` and proceeds with the code flow. To refuse signups today, raise an error from inside this function (a dedicated `invitationOnly` policy may come back if the pattern is common).
- **`signInPage`** (optional): the page `Page.protected` sends a visitor without a session to (section 7.2).
- **`role`** (optional): `user -> role`, where the user's role lives, usually a field holding an `Entity.enum` (`\u -> u.role`). Only `Auth.requireRole` reads it (section 6.3), and the app refuses to start when a service requires a role and this field is missing.
- **`sessionDuration`**: how long a session stays valid after a successful `verify-code`. Genuine product decision: 15 minutes for a banking app, 30 days for a consumer SaaS, 1 year for "remember me forever" social apps. Affects both the cookie's `Max-Age` and the server-side `auth_sessions.expires_at`. After the duration elapses the session is hard-expired (no refresh; the user signs in again).

Everything else, cookie name, code length and TTL, retry attempts, rate limits, email body, SameSite, is fixed by safe defaults. See §15 for what would have to change to make any of them configurable.

### 4.2 The email body

The framework sends a fixed transactional message:

```
Subject: <subject from Auth.config>

Your sign-in code is 123456.

It expires in 10 minutes. If you didn't request this, you can ignore this email.
```

The subject line carries the app's brand; the body is intentionally generic. If branded body templates become a real need, they'll come back via an additional `body` field on the `email` record.

### 4.3 `mar.json` integration

`Auth.config` reads two things from the manifest:

1. **SMTP credentials**: already documented as `mail.smtpHost` / `mail.smtpPort` / `mail.smtpUsername` / `mail.smtpPassword`. The auth runtime uses these to send codes; user code never touches the SMTP layer.
2. **Session secret**: used to derive HMACs for stored code/token hashes. New manifest key:
   ```json
   {
     "auth": {
       "sessionSecret": "env:MAR_SESSION_SECRET"
     }
   }
   ```
   `mar dev` generates a random secret on first run and writes it to `.mar/dev-secrets.json` (gitignored), so local development works without any setup. Production deploys must set the env var; `mar build` rejects manifests that use a literal value (the same secret-checking rule already enforced for `smtpPassword`).

These are just defaults; the user can override per-app via additional `Auth.config` fields if they ever need to.

## 5. Auto-managed entities

The framework adds two tables on first call to `Auth.config`. They are migrated automatically (same mechanism as user entities), they live in the same SQLite database (via `database.path` in mar.json), and user code does not query them.

### 5.1 `auth_codes`

```sql
CREATE TABLE _mar_auth_codes (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    email       TEXT    NOT NULL,
    code_hash   TEXT    NOT NULL,        -- HMAC-SHA256(secret, code)
    attempts    INTEGER NOT NULL DEFAULT 0,
    expires_at  INTEGER NOT NULL,         -- unix seconds
    created_at  INTEGER NOT NULL,
    locked_at   INTEGER,                   -- not written: a code whose attempts reached 5 takes no more guesses
    client_hash TEXT                       -- HMAC-SHA256(secret, the asking client's key); NULL for no key (§8.4)
);
CREATE INDEX _mar_auth_codes_email_idx ON _mar_auth_codes(email);
CREATE INDEX _mar_auth_codes_expires_idx ON _mar_auth_codes(expires_at);
```

A row is written only once the code's mail has gone out (§8.4). A background sweep (once a day, single goroutine) deletes rows where `expires_at < now() - 1 day`, and storing a code deletes the same address's rows past that point. The extra day of grace is just to give us a small audit window during incident triage; nothing in the user-facing flow depends on it.

The per-address code budget (§8.4) has its own table, shared with the admin panel's sign-in (`door` is `user` or `admin`):

```sql
CREATE TABLE _mar_code_sends (
    id       INTEGER PRIMARY KEY,
    door     TEXT    NOT NULL,
    email    TEXT    NOT NULL,
    sent_at  INTEGER NOT NULL          -- unix seconds
);
CREATE INDEX _mar_code_sends_key_idx ON _mar_code_sends(door, email, sent_at);
```

One row per code an address was sent, or is being sent. Only the last day counts, so asking for a code deletes the address's older rows, and the daily sweep deletes everyone's.

### 5.2 `auth_sessions`

```sql
CREATE TABLE _mar_auth_sessions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    token_hash  TEXT    NOT NULL UNIQUE,   -- HMAC-SHA256(secret, raw_token)
    user_id     INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    created_at  INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL,
    auth_table  TEXT,                      -- the Auth entity's table at sign-in
    identity    TEXT                       -- the address signed in with, folded
);
CREATE INDEX _mar_auth_sessions_token_idx ON _mar_auth_sessions(token_hash);
CREATE INDEX _mar_auth_sessions_user_idx ON _mar_auth_sessions(user_id);
```

A session names its user by `user_id`, and an id does not belong to one person for good: a renamed table is created empty and counts from 1, and a deleted row's id can go to the next row. So a session also records the table it was minted for and the address the user signed in with, folded the way sign-in compares addresses (section 5.3). It is honored only while that table is still the Auth entity's and the row with its `user_id` still holds that address; otherwise it is deleted, and the client is signed out. A change of case or of surrounding spaces is the same address. Any other change to a user's address, by the app or by an administrator, signs that user out everywhere, and the next sign-in uses the new address.

A database whose sessions table predates `auth_table` and `identity` gets both columns at the next start, and its sessions are deleted then: none of them records what it was minted for, so every signed-in user signs in once more.

The token sent to the client is `<base64(random 32 bytes)>`. The DB stores its HMAC. A leaked DB does not expose live sessions. (HMAC instead of plain SHA256 so an attacker who steals the DB still needs the session secret to forge a token that matches a stored hash.)

The `_mar_` prefix is reserved, user `Entity.define` calls with table names starting with `_mar_` are rejected at parse time by the existing manifest checker.

### 5.3 The user entity

The user's `users : Entity User` is what it always was; the framework adds one index to its table and nothing else. The `User.id` field becomes the foreign key for `auth_sessions.user_id`, but the FK is logical (not enforced by SQLite) so that user-side deletes don't have to coordinate with framework tables.

The index makes the column `identify` names unique the way sign-in compares it:

```sql
CREATE UNIQUE INDEX "users_identity_email" ON "users" (trim("email", ' '||char(9)||char(10)||char(11)||char(12)||char(13)) COLLATE NOCASE)
```

`trim` drops the whitespace around the address (space, tab, line feed, vertical tab, form feed, carriage return) and `NOCASE` ignores the case of A to Z, which is exactly how sign-in folds what the person types. So there is never more than one row for an address, whoever writes it (`Repo`, a migration, the `sqlite3` shell), and sign-in finds that row through the index instead of reading the whole table. The index uses only SQLite built-ins, so the database stays writable from any SQLite connection.

A database that already holds two rows for one address cannot get the index. That includes two rows that differ only by a tab or a line break around the address in a database whose index trims spaces alone, as an earlier Mar wrote it: the boot rebuilds that index and checks the rows first. The boot stops and lists them:

```
Error: migration blocked for entity users: rows hold the same sign-in address in email

Hint: Sign-in reads email without case and without the whitespace around it, so each group
below is one address, and only one row of a group can be the account that signs in:

    id 1: "Bob@x.com"
    id 3: "bob@x.com"

Keep one row for each address. Give the others another address, or delete them:

    UPDATE "users" SET "email" = '<address>' WHERE "id" = <id>;
    DELETE FROM "users" WHERE "id" = <id>;

Then restart.
```

Sign-in never picks between rows: if it finds more than one for an address (in a database the index is missing from), it refuses that address.

The index is the only one the framework keeps for sign-in. When `identify` moves to another column, or the app stops using `Auth`, the boot drops the identity index of the column sign-in left, so that column takes any address again. A database made before the identity index existed also has `users_uq_email`, a unique index that compares the bytes of the address; the boot drops it once the identity index is in place, unless the entity declares it in `uniques`. Each drop is a migration step of its own, printed with the others and recorded in `_mar_schema_migrations`, and the drops come after every other step: a boot that stops on a block drops none of them.

When the `signup` callback runs (because the email wasn't in the table), the framework's INSERT happens through normal `Repo.create users { ... }`, same code path as user code, so all `Entity` constraints (NOT NULL, etc.) apply.

## 6. Server primitives

### 6.1 Auto-registered endpoints

When the app provides an `Auth.config` (section 4), the runtime auto-registers the auth endpoints. The app does not mount them; they exist as soon as auth is configured:

| Method | Path | Body | Response |
|---|---|---|---|
| POST | `/_auth/request-code` | `{ email : String }` | `{ ok: true }` (always, see section 8) |
| POST | `/_auth/verify-code` | `{ email : String, code : String }` | the User row, in the wire format Service responses use, plus `Set-Cookie` and an `X-Mar-Auth-Token` header carrying the same session token |
| POST | `/_auth/logout` | (empty) | `{ ok: true }` plus a `Set-Cookie` clearing the session |
| GET  | `/_auth/whoami` | (none) | the User row in the wire format, or `null` |

The `/_auth/*` prefix is reserved, like `/_mar/*`: a service declared at one of those paths is rejected at compile time. Frontend code never calls these paths directly; it goes through the `Auth.*` commands in section 7.

Every `POST` has to carry `Content-Type: application/json`, the body-less `logout` included, unless it carries its session as `Authorization: Bearer <token>`. One without either is refused with `415` and `{"error":"json_required"}`, and one the browser marks `Sec-Fetch-Site: cross-site` with `403` and `{"error":"cross_site_request"}` (section 8.6). The web and iOS runtimes send the header; a hand-written client, such as `curl`, has to send it too:

```sh
curl -X POST localhost:3000/_auth/logout -H 'Content-Type: application/json' -b cookies.txt
```

### 6.2 Protecting a service

A service is made authenticated by wrapping its handler with `Auth.protect`:

```elm
Auth.protect : Service req resp -> (req -> User -> Task resp) -> ExposedService
```

`Auth.protect` injects the signed-in `User` as the handler's second argument and rejects the request with `401` before the handler runs when there is no valid session. The frontend sees the same `Service` value either way:

```elm
listMyNotesImpl : () -> User -> Task (List Note)
listMyNotesImpl _ user =
    Repo.findBy notes { authorId = user.id }

services =
    [ Auth.protect Shared.listMyNotes listMyNotesImpl
    , Auth.protect Shared.createNote  createNoteImpl
    ]
```

`Auth.protect` only asks that someone is signed in. To also require a role, or a rule about the row the request touches, add the gates in section 6.3. Services that do not need a user use `Service.implement` instead of `Auth.protect` and receive no user.

On a protected request the runtime:

1. reads the session cookie (or the `Authorization: Bearer ...` header, see section 7),
2. looks up `auth_sessions` by `HMAC(secret, token)`,
3. if found and not expired, loads the user via `Repo.findById users session.user_id`, updates `last_used_at`, and calls the handler with that user,
4. otherwise returns `401`, and the handler never runs.

### 6.3 Authorization gates

Three decorators add a gate to a protected service. Each one takes the service and gives it back with one more check:

```elm
Auth.requireRole  : role -> ExposedService -> ExposedService
Auth.authorize    : (req -> User -> Task (Maybe row)) -> (req -> User -> row -> Bool) -> ExposedService -> ExposedService
Auth.requireOwner : (req -> User -> Task (Maybe row)) -> (row -> Int) -> ExposedService -> ExposedService
```

- **`Auth.requireRole Admin`** lets the request through only when the user's role, read with `Auth.config`'s `role` (section 4.1), equals `Admin`. A misspelled constructor such as `Adimn` is a compile error, and a value of a kind the role column never holds stops the app at start.
- **`Auth.authorize load allowed`** runs `load` to find the row the request is about, then asks `allowed request user row`. `load` answering `Nothing` refuses with 404; `allowed` answering `False` refuses with 403.
- **`Auth.requireOwner load owner`** is `Auth.authorize` with the rule "`owner row` is the signed-in user's id".

They are written after `Auth.protect`, one per line, so the service list reads as the app's security policy:

```elm
services =
    [ Auth.protect Shared.listNotes listNotes

    , Auth.protect Shared.editNote editNote
        |> Auth.requireOwner loadNote (\note -> note.authorId)
        |> Auth.authorize loadNote (\_ _ note -> not note.archived)

    , Auth.protect Shared.deleteNote deleteNote
        |> Auth.requireRole Admin
        |> Auth.authorize loadNote sameTeam
    ]
```

**Every gate counts.** Gates stack, and the handler runs only when every one of them passes. `editNote` above answers its owner, and only while the note is not archived; anyone else gets 403.

**The order is defined.** The request goes to the service whose verb and path take its URL; a URL that no service takes never reaches one (see [`mar.md` section 4.4](./mar.md)). Before any of what follows, a `POST`, `PUT`, `PATCH` or `DELETE` that does not say it is JSON is refused with 415, one the browser marks cross-site with 403 (section 8.6), and a body larger than `server.maxBodyBytes` with 413. Then:

1. No session: 401. The body has been read but nothing of the request is decoded or checked, and no gate and no loader runs.
2. A request that cannot be read (a body or `q` that is not JSON, a path parameter sent again in the body) or that does not match the declared type: 422.
3. The role gates, all of them, wherever they are written: 403 when one does not match. They come first because they read nothing from the database, so someone without the role cannot learn which ids exist by telling a 404 from a 403.
4. The `authorize` and `requireOwner` gates, in the order they are written. Each runs its own loader once: `Nothing` is 404, a refusing rule is 403. The first refusal is the answer, and the gates after it do not run.
5. The handler.

Two gates with the same loader run it twice, once each. A handler receives the request and the user, not the rows the gates loaded: when it needs the row, it loads it.

A user holds one role, so two `Auth.requireRole` with different roles on one service could never both pass. The app refuses to start instead, and names the service. To let several roles in, check the role in an `Auth.authorize` rule.

Gates run on the server, before the handler. The web and iOS apps never run them, so there is nothing a client can skip.

## 7. Frontend primitives

The frontend never calls `/_auth/*` directly. The Auth module exposes commands
that wrap those calls and deliver typed outcomes, one outcome union per
endpoint (a page only matches what can happen to it; there is no shared
auth error catch-all). Transport failures arrive as `Service.Error` in the
Err, exactly like a `Service.call`.

```elm
type Auth.RequestOutcome
    = CodeSent          -- never reveals whether the email has an account
    | InvalidEmail      -- malformed address, or longer than 254 characters
    | RateLimited

type Auth.VerifyOutcome user
    = SignedIn user     -- the app's own user record
    | WrongCode
    | TooManyAttempts
```

```elm
Auth.requestCode : { email : String }
    -> (Result Service.Error Auth.RequestOutcome -> msg) -> Cmd msg
-- CodeSent answers for unknown emails too, to avoid enumeration.

Auth.verifyCode : { email : String, code : String }
    -> (Result Service.Error (Auth.VerifyOutcome user) -> msg) -> Cmd msg
-- On Auth.SignedIn the cookie/Bearer token is already stored. The user value
-- is the complete row from the user entity, in the app's own User type.

Auth.logout : (Result String () -> msg) -> Cmd msg
-- Clears the cookie / forgets the Bearer token client-side, AND invalidates
-- the session row server-side. Idempotent.

Auth.me : (Result String (Maybe user) -> msg) -> Cmd msg
-- One-shot fetch of the current user. Nothing when not authenticated.
```

The outcome constructors are matched qualified, like `Service.Error`'s:

```elm
CodeVerified (Ok (Auth.SignedIn user)) -> ...
CodeVerified (Ok Auth.WrongCode)       -> ...
CodeVerified (Ok Auth.TooManyAttempts) -> ...
CodeVerified (Err why)                 -> ... -- transport; Service.errorToString
```

Note that `Auth.verifyCode` resolves to a `User`, not a `Session`. Sessions are an implementation detail; user code never holds a token.

### 7.1 Bootstrap on page load

When the runtime fetches `/_mar/program.json` to boot a frontend, the server inlines the current user (if authenticated) into the bootstrap payload:

```js
// program.json
{
  "module": { ... },
  "entry": "main",
  "session": { "user": { "id": 7, "email": "a@b.c", "name": "Alice" } }
}
```

This means a `Page.protected` page gets its `User` **synchronously** on first mount: no flash of unauthenticated content and no extra request. After login (`Auth.verifyCode` resolves), the runtime refreshes this in-memory bootstrap so the next page also sees the current user. For long-running sessions a page can call `Auth.me` to re-fetch.

### 7.2 Page-level auth requirement (recap)

A page chooses its auth posture through the `Page.*` combinator it is built from (see [`mar.md` section 5.2](./mar.md)):

| Combinator | Behavior on navigation |
|---|---|
| `Page.create` / `Page.dynamic` | Mounts unconditionally (public). |
| `Page.protected` / `Page.dynamicProtected` | Runs `Auth.me`; mounts with the `User` if there is a session, otherwise redirects to the sign-in page. |

The sign-in page is declared once, in `Auth.config`:

```elm
auth : Auth { id : Int, email : String }
auth =
    Auth.config
        { entity          = Backend.Users.users
        , identify        = \u -> u.email
        , signInPage      = Frontend.SignIn.page
        , email           = { subject = "Your sign-in code" }
        , signup          = \userEmail -> { email = userEmail }
        , sessionDuration = Time.days 30
        }
```

`Page.protected` redirects there when there is no session. After a successful `Auth.verifyCode`, the sign-in page calls `Auth.completeSignIn`, which returns the user to wherever the redirect came from (or home).

## 8. Security considerations

The framework owns these concerns; the user does not need to think about them.

### 8.1 Code generation
- **Length:** 6 digits (configurable: 4–10).
- **Source:** `crypto/rand`. Never `math/rand`.
- **Encoding:** decimal digits only (so codes are easy to type; no ambiguous `0`/`O`).
- **Storage:** HMAC-SHA256 with the session secret. No reversible encryption, no plaintext storage. Codes only exist in plaintext for the moment between generation and email send, and the hash is stored only once the mail has gone out.

### 8.2 Comparison
- **Constant-time:** all hash comparisons use `crypto/subtle.ConstantTimeCompare`. No early-exit on first-byte mismatch.

### 8.3 Email enumeration
- **Symmetric responses:** `request-code` always returns `200 OK { ok: true }` after the same minimum-time delay (~150 ms) regardless of whether the email exists. Attackers cannot tell from the response whether an account exists.
- **Symmetric errors:** `verify-code` returns the same generic `InvalidCode` for "no such email", "no such code", "expired code", "wrong code". Distinct only when locked out (then `TooManyAttempts`) or rate-limited (then `RateLimited`). The admin panel's verify-code answers `invalid_code` on the last guess too ([admin-panel.md](admin-panel.md) §3.3).

### 8.4 Brute force
Why guessing is bounded this way, and what was rejected: [ADR 0047](adrs/0047-guessing-at-sign-in-codes-is-bounded-per-address.md).

- **Per-code attempts:** each code takes 5 guesses (fixed). A guess is counted before it is compared, in the one statement that picks the code (`UPDATE ... SET attempts = attempts + 1 ... RETURNING`), so however many guesses arrive at once, no code is compared against more than 5 of them. The fifth wrong guess answers `TooManyAttempts`; after it the code takes no guess at all, and the next one goes to the next newest live code asked for with the same key (below), if there is one.
- **A code answers to the client that asked for it:** every client keeps a key of its own, a random string (the browser in `localStorage`, the iPhone app in the Keychain), and sends it in an `X-Mar-Sign-In-Key` header when it asks for a code and with every guess. A code keeps the key's hash, and a guess counts only against the codes asked for with the same key: a wrong guess from anyone else does not reach the code and spends none of its 5 guesses. So someone who knows an address cannot spend the codes its owner asks for. A code mailed because someone else asked for it is refused in the owner's app; the owner asks for their own. An app built with an earlier Mar sends no key: it asks for codes no keyed guess reaches, and guesses only at those.
- **Per-address code budget:** an address is sent at most 3 codes in any hour and 10 in any day (fixed), counted in the database (`_mar_code_sends`, §5.1), so the count holds however many client networks ask, and through a restart. With 5 guesses a code, that is at most 50 guesses a day at one address's codes: a year of it gives a stranger about a 2% chance at one account, and sends its owner some 3,650 codes they did not ask for. The address is charged only for a code that is actually sent to it: a request refused for any reason (the client's own limit, a failed send) gives its place back. And a code is stored only once its mail has gone out, so no code exists that nobody was sent: none can be guessed while its mail is on the way, or after it failed. Past the budget, request-code answers `RateLimited` with `retryAfter`. The admin panel's sign-in counts the same way, with a budget of its own ([admin-panel.md](admin-panel.md) §3.3).
- **Per-client request rate:** 20 code requests per client network per hour (fixed), counted on every request that gets past the email-shape check. A client network is an IPv4 address, or the `/64` of an IPv6 address: a `/64` is the smallest block a provider hands out, and its owner can use any of its 2^64 addresses, so counting addresses one by one would give such a client a fresh budget per address. The address is the connection's, or the `X-Forwarded-For` hop when the connection comes from a trusted proxy (`server.trustedProxies`): the list, every line of it, is read from the right, and the first hop that is not a trusted proxy is the client. A hop may carry a port or brackets (`192.0.2.1:443`, `[2001:db8::1]:443`), which are dropped. An entry that is not an address ends the walk, and the last address a trusted proxy wrote counts instead, so no text a client writes becomes its key. Sliding window in memory (no extra DB pressure); restarting the server resets it. `RateLimited` carries `retryAfter` in the body. This limit brakes traffic and protects no account: one client may hold many networks (an IPv6 `/48`, which tunnel brokers hand out, holds 65,536 `/64`s). What bounds guessing is the per-address budget above.
- **What a stranger can still do to an address.** Anyone may ask for codes for any address, so someone else can use up an address's codes for the hour (or the day); until a place frees up, its owner cannot get a new code. It takes 3 requests from the attacker's own per-client budget per address and hour, it sends the owner real mail they can see, a code the owner already asked for keeps all its guesses, and sessions already open keep working. The budget counts per address on purpose: counted per address and client, every new client network would bring more codes and more guesses against the same account.
- **Memory.** The per-client limits, and the gateway limit in front of every request (`rateLimit` in `mar.json`), count per client network and remember at most a fixed number of keys: 10,000 for each sign-in limit, 50,000 for the gateway. A key longer than 64 bytes is kept as its SHA-256, and an address longer than 254 characters, which no mail can reach, is refused as `InvalidEmail` before any limit sees it. So a full limit takes about 3 MB (per client network) or 8 MB (the gateway), however many keys arrive and however long they are. Past the cap, the key used least recently is forgotten and starts over. None of these limits protects an account, so what a forgotten key costs is braking; the per-address budget is in the database and forgets nothing.

### 8.5 Session hygiene
- **Token entropy:** 32 random bytes from `crypto/rand`, base64url-encoded.
- **Cookie attributes:** `HttpOnly; SameSite=Lax; Path=/`. `Secure` is added automatically when the request was over HTTPS (or `server.publicUrl` starts with `https://`). `Lax` is fixed (not configurable): a cross-site POST does not carry the cookie, while a legitimate top-level navigation (clicking a link in an email pointing back to the app) does. It does not stop a cross-site form from *setting* a cookie, or a sibling subdomain from sending one; section 8.6 covers those. Apps that need `Strict` would have to opt into a more conservative posture explicitly; that knob isn't shipped in v1.
- **Rotation:** on every login (verify-code), the token is fresh, even if the same user logs in twice in parallel, neither knows the other's token. There is no "token refresh"; sessions live for `session.duration` and then expire absolutely. `last_used_at` is purely informational (for an eventual "your active sessions" UI).
- **Logout invalidation:** `auth_sessions` row is deleted server-side, so a stolen cookie stops working at the moment of logout. Cookie is also overwritten with `Max-Age=0` to clear the browser store.
- **Sessions follow the person, not the id:** a session stops working when its user's row is deleted, when its id goes to another row, when the user's address changes, or when the Auth entity moves to another table (section 5.2).

### 8.6 What the framework does NOT do (intentionally)
- **No CSRF token.** The code does not stand in for one: it proves the request knows a code, not that the browser sending it is the owner's. An attacker can request a code for their own address and have the victim's browser submit it, from an auto-submitting `<form method=POST enctype=text/plain>` whose one field is named so that the body reads as JSON. The answer is a top-level navigation, so its `Set-Cookie` replaces the victim's session, and whatever the victim enters next lands in the attacker's account (login CSRF). The same form can sign a visitor out, and from a sibling subdomain, whose requests are same-site and carry the `Lax` cookie, it reaches any service. What the framework does instead: every request that can change something, to `/_auth/*`, to `/_mar/admin/auth/*` and to every `POST`/`PUT`/`PATCH`/`DELETE` service, has to say `Content-Type: application/json` (parameters such as `charset` allowed), with or without a body. A form cannot send that type, and a page on another origin can only send it through `fetch` after a CORS preflight, which the server never approves. A request that carries its session as `Authorization: Bearer <token>` passes without it, for the same reason: a browser never adds a bearer token on its own (only the schemes it answers a `401` with, such as Basic), and another origin can only set one through `fetch`, after the preflight. The iPhone app carries one on every request to its server once signed in, so an iPhone app built with an earlier Mar, whose sign-out and body-less `DELETE`s carry no `Content-Type`, keeps working against this server. (Such an app's body-less request made while signed out, a public `DELETE` say, is refused until the app is rebuilt.) A request the browser marks `Sec-Fetch-Site: cross-site` is refused as well. `GET` and `HEAD` are not checked: they change nothing.
- **No password reset flow:** there are no passwords.
- **No email-change confirmation:** out of scope for v1; user-facing apps can implement it on top of the user entity.

## 9. Dev ergonomics

### 9.1 Email in development

Configuring SMTP for local dev is friction. When `mar dev` runs and `mail.smtpHost` or `mail.smtpPassword` comes out empty, every email the app sends, sign-in codes included, is printed to the terminal where `mar dev` runs, and the handler carries on as if it had been sent. An `env:` reference to a variable that is not set comes out empty, so a project can name its production secrets and still run locally with none of them.

In `mar dev`, the `env:` references of the `mail` block read the project's `.env` only, never your shell. Those values go to a host the project names: the SMTP login at boot and every code `mar dev` mails. A project you cloned could name `env:GITHUB_TOKEN` as its SMTP password and its own server as `smtpHost`; reading the shell would send it your token. Put the SMTP settings you want `mar dev` to use in the project's `.env`. When a `mail` variable is set in your shell and `.env` lacks it, or has another value, `mar dev` says so at start. Every other `env:` reference (`auth.sessionSecret`, `deploy.*`) reads the shell first and `.env` second, and a built server reads its process environment, where the platform puts its secrets.

`.env` is read, never exported: nothing in it reaches the environment of a program `mar` starts, such as `fly` during `mar deploy`.

In production builds (`mar build`), printing is not available: a binary whose `Auth.config` (or admin panel with at least one admin) would send a code with no usable SMTP refuses to start, and one whose SMTP does not answer at boot refuses to start too.

## 10. iOS

The same backend serves the iOS app. The differences:

- **No cookies.** `/_auth/verify-code` returns the session token in the `X-Mar-Auth-Token` response header. Browsers ignore it and use the HttpOnly cookie; the iOS runtime stores it in the Keychain. The runtime's HTTP session neither stores nor sends cookies, so the `mar_session` cookie the same response sets is dropped, and a `mar_session` cookie left in the app's shared cookie jar is removed at launch and on sign-out.
- **Token storage.** The Swift runtime (`MarRuntimeIOS`) provides a small Keychain wrapper. After `Auth.verifyCode` resolves on iOS, the runtime stores the token from that header under `kSecAttrAccount = "session"`. Subsequent requests to the app's own server (the same scheme, host and port as the server URL) read it back and add `Authorization: Bearer <token>`. A request to any other origin carries no token, which is how the browser treats its cookie: `Http.get` and `Http.post` to a third-party API never see the session.
- **Logout.** `Auth.logout` POSTs the same endpoint with the token and does not wait for the answer. It clears the Keychain entry (and any session cookie) right away, so the phone is signed out even when the POST fails; the session row on the server then lasts until it expires.
- **`Auth.me` semantics.** Identical: returns `Maybe User` based on the stored token's validity.

User code is **identical** between web and iOS: the differences live entirely in the runtime. The app writes one sign-in page, both clients run it, and both reach a logged-in state through the same `Auth.verifyCode` call.


## 11. Sample app: complete login

The runnable end-to-end versions live in the repo: `examples/hello-auth` (the smallest email-plus-code login with one protected page) and `examples/team-notes` (multi-page, with dynamic routes). The pieces, in brief:

**Main.mar** wires the app and configures auth:

```elm
auth : Auth { id : Int, email : String }
auth =
    Auth.config
        { entity          = Backend.Users.users
        , identify        = \u -> u.email
        , signInPage      = Frontend.SignIn.page
        , email           = { subject = "Your sign-in code" }
        , signup          = \userEmail -> { email = userEmail }
        , sessionDuration = Time.days 30
        }


main : Cmd ()
main =
    App.fullstack
        { services = []
        , pages    = [ Frontend.SignIn.page, Frontend.Home.page ]
        }
```

**Backend/Users.mar** declares the user entity `Auth.config` points at:

```elm
users : Entity Shared.User
users =
    Entity.define
        { name = "users"
        , columns =
            { id    = Entity.serial
            , email = Entity.text Entity.notNull
            }
        , uniques = [["email"]]
        }
```

**Frontend/SignIn.mar** runs the two-step flow with typed outcomes (no error strings on the wire). The branches below are abbreviated; see the examples for full bodies:

```elm
type Msg
    = DraftChanged String
    | Submitted
    | CodeRequested (Result Service.Error Auth.RequestOutcome)
    | CodeVerified (Result Service.Error (Auth.VerifyOutcome Shared.User))


update : Msg -> Model -> (Model, Cmd Msg)
update msg model =
    case msg of
        Submitted ->
            case model.step of
                AskEmail email ->
                    ( model, Auth.requestCode { email = email } CodeRequested )

                AskCode email code ->
                    ( model, Auth.verifyCode { email = email, code = code } CodeVerified )

                _ ->
                    ( model, Cmd.none )

        CodeRequested (Ok Auth.CodeSent)       -> -- move to the code page
        CodeRequested (Ok Auth.InvalidEmail)   -> -- show "not a valid email"
        CodeRequested (Ok Auth.RateLimited)    -> -- show "too many requests"
        CodeRequested (Err why)                -> -- Service.errorToString why

        CodeVerified (Ok (Auth.SignedIn _))    -> ( model, Auth.completeSignIn )
        CodeVerified (Ok Auth.WrongCode)       -> -- show "wrong code"
        CodeVerified (Ok Auth.TooManyAttempts) -> -- show "too many tries"
        CodeVerified (Err why)                 -> -- Service.errorToString why

        DraftChanged value ->
            ( updateDraft value model, Cmd.none )


page : Page
page =
    Page.create
        { path = "/sign-in", title = "Sign in"
        , init = init, update = update, view = view
        }
```

`Auth.completeSignIn` sends the user back to wherever a 401 redirected them (or home).

**Frontend/Home.mar** is protected, so `init` receives the `User` synchronously and there is no flash of unauthenticated content:

```elm
init : Shared.User -> (Model, Cmd Msg)
init user =
    ( { user = user }, Cmd.none )


page : Page
page =
    Page.protected
        { path = "/", title = "Home"
        , init = init, update = update, view = view
        }
```

## 12. Type signature reference

The current `Auth` surface (sections 4, 6, and 7 cover each in context):

```elm
-- Configuration (Main.mar, top level)
Auth.config : { entity, identify, signInPage, role, email, signup, sessionDuration } -> Auth user

-- Backend: protect a service handler; injects the signed-in user, 401s without a session
Auth.protect : Service req resp -> (req -> User -> Task resp) -> ExposedService

-- Backend: authorization gates on a protected service; they stack, every one has to pass (section 6.3)
Auth.requireRole  : role -> ExposedService -> ExposedService
Auth.authorize    : (req -> User -> Task (Maybe row)) -> (req -> User -> row -> Bool) -> ExposedService -> ExposedService
Auth.requireOwner : (req -> User -> Task (Maybe row)) -> (row -> Int) -> ExposedService -> ExposedService

-- Frontend: the sign-in flow
Auth.requestCode    : { email : String }
    -> (Result Service.Error Auth.RequestOutcome -> msg) -> Cmd msg
Auth.verifyCode     : { email : String, code : String }
    -> (Result Service.Error (Auth.VerifyOutcome user) -> msg) -> Cmd msg
Auth.completeSignIn : Cmd msg
Auth.me             : (Result String (Maybe user) -> msg) -> Cmd msg
Auth.logout         : (Result String () -> msg) -> Cmd msg
```

The outcome unions (constructors are qualified, like `Service.Error`'s):

```elm
type Auth.RequestOutcome
    = CodeSent          -- never reveals whether the email has an account
    | InvalidEmail
    | RateLimited

type Auth.VerifyOutcome user
    = SignedIn user
    | WrongCode
    | TooManyAttempts
```

A page chooses its auth posture with `Page.create` / `Page.protected` / `Page.dynamic` / `Page.dynamicProtected` (see [`mar.md` section 5.2](./mar.md)).

## 13. Future additions

Not in v1, revisited when concrete need arises. None of these change the interface above:

- **Session list and revocation.** A service plus UI to render and revoke `auth_sessions` rows for the current user.
- **Email change flow.** Confirm the new address, then update.
- **Audit log.** An opt-in `_mar_auth_log` table.
- **Granular permissions.** A capability or policy model beyond per-handler role checks.
- **Refresh tokens.** Sessions currently live for `sessionDuration` and then hard-expire; a short access token plus a longer refresh token is doable but adds complexity v1 does not need.
- **Password or OAuth sign-in.** These would add new `Auth.*` commands (`Auth.signInWithPassword`, `Auth.signInWithGoogle`) without changing the email-code flow.
