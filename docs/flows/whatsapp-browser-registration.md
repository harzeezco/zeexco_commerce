# WhatsApp browser registration

The current passwordless flow is documented in
[WhatsApp-first registration](whatsapp-first-registration.md).

Direct browser visits use WhatsApp authentication-template OTP, followed by a
single-use registration proof. Invitations from a signed WhatsApp webhook use
an opaque onboarding token bound to the trusted sender instead. Both create an
ACTIVE merchant account without a password or email verification. Email is
optional contact information. HTTP 201 returns `next_step: ADD_FIRST_PRODUCT`.
The browser JSON endpoints also set HttpOnly access and refresh cookies after
account creation and proof consumption commit with the refresh session. Send the
configured frontend Origin and use `credentials: "include"`; then load
`GET /api/v1/auth/session` and enter the authenticated web onboarding/dashboard.
OTP verification alone does not log the user in. Native Flow and the Go-hosted
fallback form remain independent of browser session issuance.

Existing EMAIL_VERIFICATION_PENDING registrations created before this change
retain the legacy email activation/WhatsApp continuation path. They are not
silently migrated or recreated.
