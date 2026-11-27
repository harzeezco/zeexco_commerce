-- Existing users.email and password_hash are already nullable. Preserve all
-- legacy users, identities, email verification jobs and non-null email uniqueness.
CREATE TABLE whatsapp_auth_challenges (
    id UUID PRIMARY KEY,
    purpose VARCHAR(30) NOT NULL DEFAULT 'REGISTRATION' CHECK (purpose = 'REGISTRATION'),
    normalized_phone VARCHAR(16) NOT NULL CHECK (normalized_phone ~ '^\+[1-9][0-9]{6,14}$'),
    provider_user_id VARCHAR(255),
    otp_digest BYTEA NOT NULL CHECK (octet_length(otp_digest) = 32),
    status VARCHAR(20) NOT NULL DEFAULT 'PENDING'
        CHECK (status IN ('PENDING','VERIFIED','CONSUMED','EXPIRED','LOCKED','DELIVERY_FAILED')),
    expires_at TIMESTAMPTZ NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL CHECK (max_attempts BETWEEN 1 AND 10),
    resend_count INTEGER NOT NULL DEFAULT 0 CHECK (resend_count >= 0),
    last_sent_at TIMESTAMPTZ,
    verified_at TIMESTAMPTZ,
    consumed_at TIMESTAMPTZ,
    registration_token_hash BYTEA UNIQUE CHECK (octet_length(registration_token_hash) = 32),
    proof_expires_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    CHECK (expires_at > created_at),
    CHECK (attempt_count BETWEEN 0 AND max_attempts),
    CHECK (provider_user_id IS NULL OR btrim(provider_user_id) <> ''),
    CHECK (status NOT IN ('VERIFIED','CONSUMED') OR
        (verified_at IS NOT NULL AND provider_user_id IS NOT NULL AND last_sent_at IS NOT NULL
         AND registration_token_hash IS NOT NULL AND proof_expires_at > verified_at)),
    CHECK ((status = 'CONSUMED') = (consumed_at IS NOT NULL))
);
CREATE INDEX whatsapp_auth_challenges_phone_created
    ON whatsapp_auth_challenges(normalized_phone,created_at DESC);
CREATE UNIQUE INDEX whatsapp_auth_challenges_one_live_phone
    ON whatsapp_auth_challenges(normalized_phone) WHERE status IN ('PENDING','VERIFIED');
