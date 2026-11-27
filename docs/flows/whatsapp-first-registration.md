# WhatsApp-first merchant registration

WhatsApp is the primary merchant identity: `(META_WHATSAPP, provider_user_id)`
uniquely identifies a user. Business membership scopes that user to a business.
Email is optional contact information. New accounts are ACTIVE with a NULL
password hash and do not create email-verification rows or email-delivery jobs.
Non-null email remains case-insensitively unique. Existing accounts are never
automatically linked based on email matching.

## Direct browser signup

1. `POST /api/v1/auth/whatsapp-otp/request` with
   `{"whatsapp_number":"+2348012345678"}`. The server validates international
   E.164 syntax (not national numbers); actual access is proved by receiving the
   code. Response: HTTP 202 with `challenge_id`, `expires_at`, and a neutral message.
2. `POST /api/v1/auth/whatsapp-otp/verify` with `challenge_id` and a six-digit
   `otp` string. Response: HTTP 200 with `registration_challenge_token`.
3. `POST /api/v1/auth/register` with that token, `first_name`, `last_name`,
   `business_name`, and optional `email` (omitted, null or a valid address).
   Do not send a password, phone, provider identity, or `otp_verified` flag.
4. HTTP 201 returns `user`, `business`, and `next_step: ADD_FIRST_PRODUCT`.
   The response sets the same HttpOnly access and refresh cookies as web login.
   Send the exact configured frontend `Origin` and use credentialed requests
   (`credentials: "include"`). Then load `GET /api/v1/auth/session` to initialize
   frontend authorization and continue to the dashboard/first-product screen.
   Credentials are never included in the JSON response.

The provider identity is bound to the challenge only from the successful Cloud
API response's single `contacts` entry: its `input` must match the destination
sent to Meta, and its `wa_id` must be present. We do not derive `wa_id` from the
browser's number. If Meta omits that mapping (including unsupported future
identity representations), delivery fails closed with HTTP 503 and cannot be
verified. Provider acceptance alone does not prove ownership; the correct OTP
must still be supplied. See Meta's official [Cloud API collection](https://www.postman.com/meta/whatsapp-business-platform/documentation/wlk6lh4/whatsapp-cloud-api).

## WhatsApp-originated browser signup and native Flow

A verified Meta webhook establishes the sender identity and creates the existing
`whatsapp_onboarding_sessions` record. The invitation opens
`${PUBLIC_FRONTEND_BASE_URL}/register?token=<opaque-token>` or the native Flow.
Browser clients validate the invitation with
`GET /api/v1/whatsapp/onboarding/validate?token=...`, then submit the profile and
`onboarding_token` to `/api/v1/auth/register` or
`/api/v1/whatsapp/onboarding/register`. Submit exactly one proof type.
Both browser JSON registration endpoints establish a web session on success and
require the configured frontend Origin, just like password login. Token
validation and OTP verification alone do not establish a logged-in session.

A valid onboarding token is a high-entropy, short-lived bearer capability sent
only to the trusted WhatsApp sender. It can safely avoid a second OTP. Go locks
and consumes its server-owned session; a browser cannot substitute a different
phone or provider identity. Link forwarding/theft transfers this capability:
never log it, send it to analytics, or share it. The Go-hosted fallback form
`/get-started?t=...` collects only the same profile fields and optional email.

Native Flow requests still require the Meta signature and RSA/AES decryption.
Only the trusted session behind `flow_token` supplies identity. Native and
browser paths call `merchantaccount.Service.Create` within the transaction that
consumes their respective proof. It creates the ACTIVE user/business, OWNER
membership, unique WhatsApp identity, and audits. The onboarding session becomes
`FIRST_PRODUCT_PENDING`. A new `WHATSAPP_REGISTRATION_COMPLETED` audit joins the
existing user/business/identity/onboarding audits; OTP request/verification/failure
audits contain challenge IDs, never codes or proof secrets.

Native completion, web OTP registration and welcome preparation coordinate with
the same provider-identity advisory lock before locking an onboarding session.
Welcome preparation rechecks the identity after taking that lock, so a delayed
unknown-sender result cannot restart onboarding for an account created meanwhile.
If a welcome-delivery lease expires and its token is rotated, a late result from
the previous delivery cannot acknowledge or release the newer invitation's claim.

The checked-in Flow now declares a nonterminal REGISTRATION screen and terminal
SUCCESS screen matching the backend response. Re-upload/publish this JSON when
Meta permits; this task does not provision or publish Meta assets.

## OTP security and delivery

Codes use `crypto/rand` (including leading zeros). Storage is HMAC-SHA256 over
purpose, random challenge ID, normalized phone and code, using a dedicated secret
of at least 32 decoded bytes. Verification uses constant-time digest comparison
under a row lock. Incorrect attempts commit even when verification returns an
error. Codes expire in five minutes and lock after five failed attempts by
default. Codes cannot be verified again after successful verification.

Successful verification issues a separate 32-byte random bearer proof, stored
only as SHA-256 and valid for ten minutes by default. Account creation and proof
consumption commit atomically. Replays fail. DB uniqueness prevents two users
from acquiring the same provider identity; transaction failure rolls back the
user, business, membership, identity and proof consumption together.

Each resend creates a fresh challenge and invalidates outstanding challenges and
proofs for that phone. Persistent per-number limits default to one request per
minute and five per hour, including delivery failures. A per-number advisory lock
prevents concurrent requests bypassing these limits. Request and verification
also use the existing per-client IP limiter (5 and 20 per rate-limit window).
Registration retains the existing IP limit. These IP limits are process-local;
number and attempt limits survive API restarts and multiple instances.
Per-number HTTP 429 responses include the remaining resend/hourly cooldown in
`Retry-After`, rounded up to whole seconds.

The delivery abstraction sends only a pre-approved AUTHENTICATION copy-code
template, supplying the code to both body and URL-button parameters. It never
falls back to free-form OTP text, so it supports delivery outside the 24-hour
customer-service window. Operators must provision the right template/category;
this code does not approve or create it. See Meta's [authentication template reference](https://www.postman.com/meta/whatsapp-business-platform/request/qzriq9r/create-authentication-template-w-otp-copy-code-button?tab=body).

Required API configuration (plus existing Cloud API access token/phone ID/version):

| Variable | Default / requirement |
|---|---|
| `WHATSAPP_OTP_TEMPLATE_NAME` | Required approved authentication template |
| `WHATSAPP_OTP_TEMPLATE_LANGUAGE` | `en_US` |
| `WHATSAPP_OTP_HMAC_SECRET_BASE64` | Required dedicated random secret, >=32 decoded bytes |
| `WHATSAPP_OTP_TTL` | `5m`, maximum `10m` |
| `WHATSAPP_OTP_PROOF_TTL` | `10m`, maximum `30m` |
| `WHATSAPP_OTP_MAX_ATTEMPTS` | `5`, allowed 1–10 |
| `WHATSAPP_OTP_RESEND_INTERVAL` | `1m`, allowed `30s`?`1h` |
| `WHATSAPP_OTP_MAX_REQUESTS_PER_HOUR` | `5`, allowed 1–20 |

Missing required configuration fails API startup. Configure the same HMAC secret
on every API instance. Rotating it invalidates outstanding codes. No codes or
proofs are stored in plaintext, returned in errors, or logged. Authentication
template failures log only HTTP status and numeric provider error codes, excluding
provider-controlled diagnostic text and identifiers that could echo a code.
Other Cloud API errors redact invitation tokens even when Meta echoes only a
URL query value or places a secret in its error type or trace identifier.
Database retention
and operational cleanup for old challenges remain an operations follow-up.

## Legacy compatibility and remaining work

Migration 000015 only adds the challenge table and indexes. Email and password
are already nullable. No users, identities, email jobs, or verification records
are deleted. Existing PENDING email registrations can still activate using the
retained email subsystem; their sessions keep EMAIL_VERIFICATION_PENDING. New
OTP registration will not take over such a reserved identity. Existing ACTIVE
accounts are never recreated or automatically merged.

The old email/password registration service/controller remain internal legacy
code for compatibility tests; the public registration routes use the new service.
Existing password login, refresh and email-verification endpoints remain. A NULL
password is explicitly rejected by legacy login after a dummy password check.
Optional contact email does not become a login credential. A correct password
for a legacy PENDING account can still request verification email redelivery.

OTP requests send regardless of account existence, using neutral responses.
Delivery availability can still be inferred; final registration reports a generic
account/contact conflict after ownership proof. Non-null email uniqueness remains
a potential contact enumeration tradeoff. There is no automatic account linking.

Browser signup creates the account and refresh session in the same PostgreSQL
transaction that consumes the proof. Access-token signing failures and session
persistence failures roll back account creation and leave the proof usable for
retry. Cookies are sent only after commit. Native WhatsApp Flow and the Go-hosted
fallback form do not create browser sessions. Purpose-bound OTP login for
returning passwordless users, recovery and account linking remain future work.
New users can also be recognized by incoming WhatsApp identity. Product upload
and coexistence remain future steps.

Direct web signup persists the first-product invitation as pending; a later
inbound WhatsApp message opens the normal messaging window and sends it.
Trusted-invitation/native signup retains the existing immediate completion reply.
Outbound replies still have the existing retry-on-next-distinct-message behavior,
not a new delivery outbox. The first-product button remains a placeholder.

## Validation

Run `go test ./...`. With a dedicated `TEST_DATABASE_URL` whose database name
contains `test`, run `go test -tags=integration ./...`. New database tests exercise
OTP expiry/locking/resend bounds, no email jobs, optional email, proof replay,
rollback, concurrency, provider identity uniqueness and equivalent native/web
account states. Tests create isolated schemas and never target production data.
