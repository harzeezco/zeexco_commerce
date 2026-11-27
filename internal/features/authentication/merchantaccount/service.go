// Package merchantaccount owns deterministic account creation for already-trusted
// WhatsApp identities. Proof verification belongs to its callers.
package merchantaccount

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"unicode/utf8"

	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var ErrIdentityConflict = errors.New("WhatsApp identity is already linked")

type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return e.Message }

func Normalize(input models.RegistrationInput) (models.RegistrationInput, error) {
	input.FirstName = strings.Join(strings.Fields(input.FirstName), " ")
	input.LastName = strings.Join(strings.Fields(input.LastName), " ")
	input.BusinessName = strings.Join(strings.Fields(input.BusinessName), " ")
	input.Email = strings.ToLower(strings.TrimSpace(input.Email))
	for _, field := range []struct {
		name, value string
		limit       int
	}{
		{"first_name", input.FirstName, 100}, {"last_name", input.LastName, 100}, {"business_name", input.BusinessName, 200},
	} {
		if strings.ContainsRune(field.value, '\x00') {
			return models.RegistrationInput{}, &ValidationError{field.name, fmt.Sprintf("%s contains an invalid character", field.name)}
		}
		if field.value == "" || utf8.RuneCountInString(field.value) > field.limit {
			return models.RegistrationInput{}, &ValidationError{field.name, fmt.Sprintf("%s is required and must be %d characters or fewer", field.name, field.limit)}
		}
	}
	if input.Email != "" {
		address, err := mail.ParseAddress(input.Email)
		if len(input.Email) > 255 || err != nil || address.Address != input.Email {
			return models.RegistrationInput{}, &ValidationError{"email", "email address is invalid"}
		}
	}
	input.PasswordHash = ""
	return input, nil
}

type TrustedIdentity struct{ Provider, ProviderUserID, Source, OnboardingSessionID string }

type Service struct{}

// Create runs inside the caller's transaction so proof consumption and account
// creation either commit together or roll back together.
func (Service) Create(ctx context.Context, tx pgx.Tx, identity TrustedIdentity, profile models.RegistrationInput) (models.Registration, error) {
	input, err := Normalize(profile)
	if err != nil {
		return models.Registration{}, err
	}
	if identity.Provider != "META_WHATSAPP" || identity.ProviderUserID == "" || identity.Source == "" {
		return models.Registration{}, errors.New("trusted WhatsApp identity and source are required")
	}
	var result models.Registration
	err = tx.QueryRow(ctx, `INSERT INTO users(first_name,last_name,email,password_hash,status)
		VALUES ($1,$2,NULLIF($3,''),NULL,'ACTIVE')
		RETURNING id::text,first_name,last_name,COALESCE(email,''),status,created_at,updated_at`,
		input.FirstName, input.LastName, input.Email).Scan(&result.User.ID, &result.User.FirstName, &result.User.LastName, &result.User.Email, &result.User.Status, &result.User.CreatedAt, &result.User.UpdatedAt)
	if unique(err, "users_email_unique") {
		return result, models.ErrEmailAlreadyRegistered
	}
	if err != nil {
		return result, fmt.Errorf("create merchant user: %w", err)
	}
	err = tx.QueryRow(ctx, `INSERT INTO businesses(name,status) VALUES ($1,'ACTIVE')
		RETURNING id::text,name,status,created_at,updated_at`, input.BusinessName).Scan(&result.Business.ID, &result.Business.Name, &result.Business.Status, &result.Business.CreatedAt, &result.Business.UpdatedAt)
	if err != nil {
		return result, fmt.Errorf("create merchant business: %w", err)
	}
	err = tx.QueryRow(ctx, `INSERT INTO business_memberships(business_id,user_id,role) VALUES ($1,$2,'OWNER')
		RETURNING id::text,business_id::text,user_id::text,role,created_at`, result.Business.ID, result.User.ID).Scan(&result.Membership.ID, &result.Membership.BusinessID, &result.Membership.UserID, &result.Membership.Role, &result.Membership.CreatedAt)
	if err != nil {
		return result, fmt.Errorf("create owner membership: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO whatsapp_identities(user_id,provider,provider_user_id) VALUES ($1,$2,$3)`, result.User.ID, identity.Provider, identity.ProviderUserID)
	if unique(err, "whatsapp_identity_unique") {
		return result, ErrIdentityConflict
	}
	if err != nil {
		return result, fmt.Errorf("link merchant identity: %w", err)
	}
	for _, event := range []string{"USER_REGISTERED", "BUSINESS_CREATED", "WHATSAPP_IDENTITY_LINKED", "WHATSAPP_REGISTRATION_COMPLETED", "WHATSAPP_ONBOARDING_COMPLETED"} {
		_, err = tx.Exec(ctx, `INSERT INTO audit_events(actor_user_id,business_id,event_type,metadata)
			VALUES ($1,$2,$3,jsonb_build_object('source',$4::text,'onboarding_session_id',NULLIF($5::text,'')))`, result.User.ID, result.Business.ID, event, identity.Source, identity.OnboardingSessionID)
		if err != nil {
			return result, fmt.Errorf("audit merchant registration: %w", err)
		}
	}
	if session := input.RefreshSession; session != nil {
		if session.IssueAccessToken != nil {
			if err := session.IssueAccessToken(result.User.ID); err != nil {
				return result, fmt.Errorf("issue registration access token: %w", err)
			}
		}
		if len(session.TokenHash) != 32 || !session.ExpiresAt.After(session.CreatedAt) {
			return result, errors.New("invalid registration refresh session")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO refresh_sessions(user_id,token_hash,created_at,expires_at) VALUES ($1,$2,$3,$4)`,
			result.User.ID, session.TokenHash, session.CreatedAt, session.ExpiresAt); err != nil {
			return result, fmt.Errorf("persist registration refresh session: %w", err)
		}
	}
	return result, nil
}

func unique(err error, constraint string) bool {
	var pgerr *pgconn.PgError
	return errors.As(err, &pgerr) && pgerr.Code == "23505" && pgerr.ConstraintName == constraint
}
