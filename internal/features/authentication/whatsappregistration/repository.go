package whatsappregistration

import (
	"context"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/merchantaccount"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
	"github.com/harzeezco/zeexco_commerce/internal/features/whatsapp/onboarding"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresRepository struct {
	db            *pgxpool.Pool
	phoneNumberID string
}

func NewRepository(db *pgxpool.Pool, phoneNumberID string) *PostgresRepository {
	return &PostgresRepository{db: db, phoneNumberID: phoneNumberID}
}

func audit(ctx context.Context, tx pgx.Tx, id, event string) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit_events(event_type,metadata) VALUES ($1,jsonb_build_object('challenge_id',$2::text))`, event, id)
	return err
}

func (r *PostgresRepository) Create(ctx context.Context, c Challenge, now time.Time, cfg Config) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "WHATSAPP_OTP:"+c.Phone); err != nil {
		return err
	}
	var count int
	var first, last *time.Time
	if err = tx.QueryRow(ctx, `SELECT count(*),min(created_at),max(created_at) FROM whatsapp_auth_challenges WHERE normalized_phone=$1 AND created_at>$2`, c.Phone, now.Add(-time.Hour)).Scan(&count, &first, &last); err != nil {
		return err
	}
	var retryAfter time.Duration
	if last != nil {
		retryAfter = last.Add(cfg.ResendInterval).Sub(now)
	}
	if count >= cfg.MaxRequestsPerHour && first != nil {
		retryAfter = max(retryAfter, first.Add(time.Hour).Sub(now))
	}
	if retryAfter > 0 {
		return &RateLimitError{RetryAfter: retryAfter}
	}
	if _, err = tx.Exec(ctx, `UPDATE whatsapp_auth_challenges SET status='EXPIRED',updated_at=$2 WHERE normalized_phone=$1 AND status IN ('PENDING','VERIFIED')`, c.Phone, now); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO whatsapp_auth_challenges(id,normalized_phone,otp_digest,expires_at,max_attempts,resend_count,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$7)`, c.ID, c.Phone, c.Digest, c.ExpiresAt, c.MaxAttempts, count, now)
	if err != nil {
		return err
	}
	if err = audit(ctx, tx, c.ID, "WHATSAPP_OTP_REQUESTED"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresRepository) Delivery(ctx context.Context, id, provider string, now time.Time) error {
	var tag interface{ RowsAffected() int64 }
	var err error
	if provider == "" {
		tag, err = r.db.Exec(ctx, `UPDATE whatsapp_auth_challenges SET status='DELIVERY_FAILED',updated_at=$2 WHERE id=$1 AND status='PENDING'`, id, now)
	} else {
		tag, err = r.db.Exec(ctx, `UPDATE whatsapp_auth_challenges SET provider_user_id=$2,last_sent_at=$3,updated_at=$3 WHERE id=$1 AND status='PENDING' AND expires_at>$3`, id, provider, now)
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrDelivery
	}
	return nil
}

func (r *PostgresRepository) Verify(ctx context.Context, id string, proofHash []byte, now time.Time, ttl time.Duration, derive func(Challenge) []byte) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	c := Challenge{ID: id}
	var status string
	var attempts int
	var sent *time.Time
	err = tx.QueryRow(ctx, `SELECT normalized_phone,otp_digest,expires_at,max_attempts,status,attempt_count,last_sent_at FROM whatsapp_auth_challenges WHERE id=$1 AND purpose='REGISTRATION' FOR UPDATE`, id).Scan(&c.Phone, &c.Digest, &c.ExpiresAt, &c.MaxAttempts, &status, &attempts, &sent)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidOTP
	}
	if err != nil {
		return err
	}
	if status != "PENDING" || sent == nil || attempts >= c.MaxAttempts {
		return ErrInvalidOTP
	}
	if !now.Before(c.ExpiresAt) {
		if _, err = tx.Exec(ctx, `UPDATE whatsapp_auth_challenges SET status='EXPIRED',updated_at=$2 WHERE id=$1`, id, now); err != nil {
			return err
		}
		if err = tx.Commit(ctx); err != nil {
			return err
		}
		return ErrInvalidOTP
	}
	if subtle.ConstantTimeCompare(c.Digest, derive(c)) != 1 {
		_, err = tx.Exec(ctx, `UPDATE whatsapp_auth_challenges SET attempt_count=attempt_count+1,
			status=CASE WHEN attempt_count+1>=max_attempts THEN 'LOCKED' ELSE 'PENDING' END,updated_at=$2 WHERE id=$1`, id, now)
		if err != nil {
			return err
		}
		if err = audit(ctx, tx, id, "WHATSAPP_OTP_FAILED"); err != nil {
			return err
		}
		if err = tx.Commit(ctx); err != nil {
			return err
		}
		return ErrInvalidOTP
	}
	_, err = tx.Exec(ctx, `UPDATE whatsapp_auth_challenges SET status='VERIFIED',verified_at=$2,registration_token_hash=$3,proof_expires_at=$4,updated_at=$2 WHERE id=$1`, id, now, proofHash, now.Add(ttl))
	if err != nil {
		return err
	}
	if err = audit(ctx, tx, id, "WHATSAPP_OTP_VERIFIED"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresRepository) Register(ctx context.Context, proofHash []byte, input models.RegistrationInput, now time.Time) (*models.Registration, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	var id, status, providerID string
	var expires time.Time
	err = tx.QueryRow(ctx, `SELECT id::text,status,provider_user_id,proof_expires_at FROM whatsapp_auth_challenges WHERE registration_token_hash=$1 AND purpose='REGISTRATION' FOR UPDATE`, proofHash).Scan(&id, &status, &providerID, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidProof
	}
	if err != nil {
		return nil, err
	}
	if status != "VERIFIED" || !now.Before(expires) {
		return nil, ErrInvalidProof
	}
	// Serialize against native onboarding for the same provider identity.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "META_WHATSAPP:"+providerID); err != nil {
		return nil, err
	}
	var sessionID string
	// A web OTP signup may have an outstanding invitation from the same sender.
	// Complete that existing session, rather than leave two incompatible states.
	err = tx.QueryRow(ctx, `SELECT id::text FROM whatsapp_onboarding_sessions WHERE provider='META_WHATSAPP' AND provider_user_id=$1 AND status IN ('REGISTRATION_PENDING','EMAIL_VERIFICATION_PENDING') FOR UPDATE`, providerID).Scan(&sessionID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		var sessionStatus string
		if err = tx.QueryRow(ctx, `SELECT status FROM whatsapp_onboarding_sessions WHERE id=$1`, sessionID).Scan(&sessionStatus); err != nil {
			return nil, err
		}
		if sessionStatus == "EMAIL_VERIFICATION_PENDING" {
			return nil, merchantaccount.ErrIdentityConflict
		}
	}
	if sessionID == "" {
		// This token is never issued as an onboarding credential. Its only purpose
		// is satisfying the existing session's unique hash invariant.
		_, sessionHash, tokenErr := onboarding.NewToken()
		if tokenErr != nil {
			return nil, tokenErr
		}
		err = tx.QueryRow(ctx, `INSERT INTO whatsapp_onboarding_sessions(provider,provider_user_id,business_phone_number_id,token_hash,status,expires_at)
			VALUES ('META_WHATSAPP',$1,$2,$3,'REGISTRATION_PENDING',$4) RETURNING id::text`, providerID, r.phoneNumberID, sessionHash, now.Add(time.Hour)).Scan(&sessionID)
		if err != nil {
			return nil, err
		}
	}
	registration, err := (merchantaccount.Service{}).Create(ctx, tx, merchantaccount.TrustedIdentity{Provider: "META_WHATSAPP", ProviderUserID: providerID, Source: "WEB_OTP", OnboardingSessionID: sessionID}, input)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `UPDATE whatsapp_onboarding_sessions SET status='FIRST_PRODUCT_PENDING',completed_at=$2,linked_user_id=$3,linked_business_id=$4,updated_at=$2 WHERE id=$1`, sessionID, now, registration.User.ID, registration.Business.ID)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `UPDATE whatsapp_auth_challenges SET status='CONSUMED',consumed_at=$2,updated_at=$2 WHERE id=$1`, id, now)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &registration, nil
}
