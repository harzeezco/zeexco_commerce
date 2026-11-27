//go:build integration

package whatsappregistration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/merchantaccount"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/security"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/services"
	"github.com/harzeezco/zeexco_commerce/internal/features/whatsapp/onboarding"
	"github.com/harzeezco/zeexco_commerce/internal/platform/database"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func integrationService(t *testing.T) (*Service, *fakeDelivery, *pgxpool.Pool) {
	t.Helper()
	pool := registrationTestPool(t)
	d := &fakeDelivery{}
	s, err := NewService(NewRepository(pool, "123456"), d, nil, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	return s, d, pool
}
func verifiedProof(t *testing.T, s *Service, d *fakeDelivery, phone string) (string, string) {
	t.Helper()
	c, err := s.Request(context.Background(), phone)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := s.Verify(context.Background(), c.ID, d.code)
	if err != nil {
		t.Fatal(err)
	}
	return proof, c.ID
}
func profile(proof string) services.RegisterCommand {
	return services.RegisterCommand{RegistrationChallengeToken: proof, FirstName: "Ada", LastName: "Example", BusinessName: "Ada Store"}
}
func count(t *testing.T, pool *pgxpool.Pool, table string, want int) {
	t.Helper()
	var got int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&got); err != nil || got != want {
		t.Fatalf("%s count=%d want=%d err=%v", table, got, want, err)
	}
}

func TestPostgresOTPRegistrationAtomicAndPasswordless(t *testing.T) {
	for _, email := range []string{"", " CONTACT@Example.com "} {
		t.Run(email, func(t *testing.T) {
			s, d, pool := integrationService(t)
			proof, id := verifiedProof(t, s, d, "+2348012345678")
			var digest []byte
			var expiry time.Time
			if err := pool.QueryRow(context.Background(), `SELECT otp_digest,expires_at FROM whatsapp_auth_challenges WHERE id=$1`, id).Scan(&digest, &expiry); err != nil || len(digest) != 32 || string(digest) == d.code || expiry.After(time.Now().Add(6*time.Minute)) {
				t.Fatal("unsafe OTP persistence")
			}
			command := profile(proof)
			command.Email = email
			result, err := s.Register(context.Background(), command)
			if err != nil {
				t.Fatal(err)
			}
			if result.User.Status != "ACTIVE" || result.Business.Status != "ACTIVE" || result.Membership.Role != "OWNER" {
				t.Fatalf("invalid account state=%#v", result)
			}
			for _, table := range []string{"users", "businesses", "business_memberships", "whatsapp_identities", "whatsapp_onboarding_sessions"} {
				count(t, pool, table, 1)
			}
			for _, table := range []string{"email_verifications", "email_delivery_jobs", "refresh_sessions"} {
				count(t, pool, table, 0)
			}
			var password, storedEmail *string
			var provider, status string
			if err := pool.QueryRow(context.Background(), `SELECT password_hash,email FROM users`).Scan(&password, &storedEmail); err != nil || password != nil {
				t.Fatal("created a password")
			}
			if (email == "" && storedEmail != nil) || (email != "" && (storedEmail == nil || *storedEmail != "contact@example.com")) {
				t.Fatal("optional email representation incorrect")
			}
			if err := pool.QueryRow(context.Background(), `SELECT provider_user_id FROM whatsapp_identities`).Scan(&provider); err != nil || provider != "meta-recipient-id" {
				t.Fatal("browser phone substituted for Meta identity")
			}
			if err := pool.QueryRow(context.Background(), `SELECT status FROM whatsapp_auth_challenges WHERE id=$1`, id).Scan(&status); err != nil || status != "CONSUMED" {
				t.Fatal("proof not consumed")
			}
			if _, err := s.Register(context.Background(), command); !errors.Is(err, ErrInvalidProof) {
				t.Fatalf("proof replay err=%v", err)
			}
			if _, err := s.Verify(context.Background(), id, d.code); !errors.Is(err, ErrInvalidOTP) {
				t.Fatal("OTP reused after consumption")
			}
			count(t, pool, "businesses", 1)
		})
	}
}

func TestPostgresWebRegistrationSessionRollsBackWithAccountAndProof(t *testing.T) {
	s, d, pool := integrationService(t)
	proof, id := verifiedProof(t, s, d, "+2348012345678")
	_, hash, err := security.NewRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	command := profile(proof)
	now := time.Now().UTC()
	command.RefreshSession = &models.RegistrationSession{RefreshSessionInput: models.RefreshSessionInput{TokenHash: hash, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, IssueAccessToken: func(string) error { return errors.New("signing failed") }}
	if _, err := s.Register(context.Background(), command); err == nil {
		t.Fatal("signing failure accepted")
	}
	for _, table := range []string{"users", "businesses", "business_memberships", "whatsapp_identities", "refresh_sessions"} {
		count(t, pool, table, 0)
	}
	var status string
	if err := pool.QueryRow(context.Background(), `SELECT status FROM whatsapp_auth_challenges WHERE id=$1`, id).Scan(&status); err != nil || status != "VERIFIED" {
		t.Fatal("failed session consumed proof")
	}
	// A session insert failure must also roll back account and proof changes.
	command.RefreshSession.IssueAccessToken = nil
	if _, err := pool.Exec(context.Background(), `ALTER TABLE refresh_sessions ADD CONSTRAINT reject_registration_session CHECK (false)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Register(context.Background(), command); err == nil {
		t.Fatal("session persistence failure accepted")
	}
	count(t, pool, "users", 0)
	if _, err := pool.Exec(context.Background(), `ALTER TABLE refresh_sessions DROP CONSTRAINT reject_registration_session`); err != nil {
		t.Fatal(err)
	}
	result, err := s.Register(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	count(t, pool, "refresh_sessions", 1)
	var userID string
	if err := pool.QueryRow(context.Background(), `SELECT user_id::text FROM refresh_sessions WHERE token_hash=$1`, hash).Scan(&userID); err != nil || userID != result.User.ID {
		t.Fatal("session has wrong owner")
	}
	if _, err := s.Register(context.Background(), command); !errors.Is(err, ErrInvalidProof) {
		t.Fatal("proof replay accepted")
	}
	count(t, pool, "refresh_sessions", 1)
}
func TestPostgresOTPExpiryAttemptsAndPersistentResendLimits(t *testing.T) {
	s, d, pool := integrationService(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	s.now = func() time.Time { return now }
	s.config.MaxAttempts = 2
	c, err := s.Request(context.Background(), "+2348012345678")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Request(context.Background(), "+2348012345678"); !errors.Is(err, ErrRateLimited) {
		t.Fatal("resend not limited")
	} else {
		var limited *RateLimitError
		if !errors.As(err, &limited) || limited.RetryAfter != time.Minute {
			t.Fatalf("incorrect resend delay: %v", err)
		}
	}
	wrong := "000000"
	if d.code == wrong {
		wrong = "000001"
	}
	for range 2 {
		if _, err = s.Verify(context.Background(), c.ID, wrong); !errors.Is(err, ErrInvalidOTP) {
			t.Fatal("wrong OTP accepted")
		}
	}
	if _, err = s.Verify(context.Background(), c.ID, d.code); !errors.Is(err, ErrInvalidOTP) {
		t.Fatal("locked challenge accepted")
	}
	var status string
	var attempts int
	if err = pool.QueryRow(context.Background(), `SELECT status,attempt_count FROM whatsapp_auth_challenges WHERE id=$1`, c.ID).Scan(&status, &attempts); err != nil || status != "LOCKED" || attempts != 2 {
		t.Fatal("failure attempts were rolled back")
	}
	now = now.Add(time.Minute)
	c, err = s.Request(context.Background(), "+2348012345678")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	if _, err = s.Verify(context.Background(), c.ID, d.code); !errors.Is(err, ErrInvalidOTP) {
		t.Fatal("expired OTP accepted")
	}
	for range 3 {
		now = now.Add(time.Minute)
		if _, err = s.Request(context.Background(), "+2348012345678"); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(time.Minute)
	if _, err = s.Request(context.Background(), "+2348012345678"); !errors.Is(err, ErrRateLimited) {
		t.Fatal("hourly number limit ignored")
	} else {
		var limited *RateLimitError
		if !errors.As(err, &limited) || limited.RetryAfter != 50*time.Minute {
			t.Fatalf("incorrect hourly delay: %v", err)
		}
	}
}
func TestPostgresRegistrationProofExpiryAndRollback(t *testing.T) {
	s, d, pool := integrationService(t)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	proof, id := verifiedProof(t, s, d, "+2348012345678")
	_, err := pool.Exec(context.Background(), `INSERT INTO users(first_name,last_name,email,status) VALUES ('Legacy','User','existing@example.com','ACTIVE')`)
	if err != nil {
		t.Fatal(err)
	}
	command := profile(proof)
	command.Email = "existing@example.com"
	if _, err = s.Register(context.Background(), command); !errors.Is(err, models.ErrEmailAlreadyRegistered) {
		t.Fatalf("conflict err=%v", err)
	}
	count(t, pool, "users", 1)
	count(t, pool, "businesses", 0)
	count(t, pool, "whatsapp_onboarding_sessions", 0)
	var status string
	if err = pool.QueryRow(context.Background(), `SELECT status FROM whatsapp_auth_challenges WHERE id=$1`, id).Scan(&status); err != nil || status != "VERIFIED" {
		t.Fatal("failed registration consumed proof")
	}
	now = now.Add(s.config.ProofTTL)
	command.Email = ""
	if _, err = s.Register(context.Background(), command); !errors.Is(err, ErrInvalidProof) {
		t.Fatal("expired proof accepted")
	}
}

func TestPostgresResendInvalidatesVerifiedProof(t *testing.T) {
	s, d, pool := integrationService(t)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	proof, oldID := verifiedProof(t, s, d, "+2348012345678")
	now = now.Add(s.config.ResendInterval)
	c, err := s.Request(context.Background(), "+2348012345678")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Register(context.Background(), profile(proof)); !errors.Is(err, ErrInvalidProof) {
		t.Fatalf("superseded proof accepted: %v", err)
	}
	var status string
	if err = pool.QueryRow(context.Background(), `SELECT status FROM whatsapp_auth_challenges WHERE id=$1`, oldID).Scan(&status); err != nil || status != "EXPIRED" {
		t.Fatalf("superseded challenge status=%s err=%v", status, err)
	}
	newProof, err := s.Verify(context.Background(), c.ID, d.code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Register(context.Background(), profile(newProof)); err != nil {
		t.Fatal(err)
	}
	count(t, pool, "users", 1)
}

func TestPostgresDeliveryFailureCannotBeVerified(t *testing.T) {
	s, d, pool := integrationService(t)
	d.err = errors.New("provider unavailable")
	if _, err := s.Request(context.Background(), "+2348012345678"); !errors.Is(err, ErrDelivery) {
		t.Fatalf("delivery err=%v", err)
	}
	var id, status string
	if err := pool.QueryRow(context.Background(), `SELECT id::text,status FROM whatsapp_auth_challenges`).Scan(&id, &status); err != nil || status != "DELIVERY_FAILED" {
		t.Fatalf("challenge status=%s err=%v", status, err)
	}
	if _, err := s.Verify(context.Background(), id, d.code); !errors.Is(err, ErrInvalidOTP) {
		t.Fatal("undelivered OTP accepted")
	}
	count(t, pool, "users", 0)
}
func TestPostgresConcurrentRegistrationAndUniqueProviderIdentity(t *testing.T) {
	for _, sameChallenge := range []bool{true, false} {
		t.Run(map[bool]string{true: "same proof", false: "same identity different proofs"}[sameChallenge], func(t *testing.T) {
			s, d, pool := integrationService(t)
			first, _ := verifiedProof(t, s, d, "+2348012345678")
			second := first
			if !sameChallenge {
				second, _ = verifiedProof(t, s, d, "+2348012345679")
			}
			results := make(chan error, 2)
			var wg sync.WaitGroup
			for _, proof := range []string{first, second} {
				wg.Add(1)
				go func(p string) {
					defer wg.Done()
					_, err := s.Register(context.Background(), profile(p))
					results <- err
				}(proof)
			}
			wg.Wait()
			close(results)
			success := 0
			for err := range results {
				if err == nil {
					success++
				} else if !errors.Is(err, ErrInvalidProof) && !errors.Is(err, merchantaccount.ErrIdentityConflict) {
					t.Fatalf("unexpected concurrent error=%v", err)
				}
			}
			if success != 1 {
				t.Fatalf("success=%d want 1", success)
			}
			for _, table := range []string{"users", "businesses", "business_memberships", "whatsapp_identities"} {
				count(t, pool, table, 1)
			}
		})
	}
}
func TestPostgresNativeAndBrowserAccountsUseSameState(t *testing.T) {
	s, d, pool := integrationService(t)
	proof, _ := verifiedProof(t, s, d, "+2348012345678")
	web, err := s.Register(context.Background(), profile(proof))
	if err != nil {
		t.Fatal(err)
	}
	repo := onboarding.NewRepository(pool)
	_, hash, _ := onboarding.NewToken()
	now := time.Now().UTC()
	if _, err = repo.PrepareWelcome(context.Background(), "trusted-native-sender", "123456", hash, now, now.Add(time.Hour), now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	native, err := repo.Complete(context.Background(), hash, models.RegistrationInput{FirstName: "Ada", LastName: "Example", BusinessName: "Native Store"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if native.Registration.User.Status != web.User.Status || native.Registration.Membership.Role != web.Membership.Role || native.Registration.Business.Status != web.Business.Status {
		t.Fatal("account models diverged")
	}
	count(t, pool, "email_delivery_jobs", 0)
	count(t, pool, "email_verifications", 0)
	var pending int
	if err = pool.QueryRow(context.Background(), `SELECT count(*) FROM whatsapp_onboarding_sessions WHERE status='FIRST_PRODUCT_PENDING'`).Scan(&pending); err != nil || pending != 2 {
		t.Fatal("next onboarding state incorrect")
	}
}

func TestPostgresNativeAndBrowserRaceForSameOnboardingSession(t *testing.T) {
	s, d, pool := integrationService(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	repo := onboarding.NewRepository(pool)
	_, sessionHash, err := onboarding.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err = repo.PrepareWelcome(ctx, "meta-recipient-id", "123456", sessionHash, now, now.Add(time.Hour), now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	proof, _ := verifiedProof(t, s, d, "+2348012345678")
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		_, err := s.Register(ctx, profile(proof))
		results <- err
	}()
	go func() {
		<-start
		_, err := repo.Complete(ctx, sessionHash, models.RegistrationInput{FirstName: "Ada", LastName: "Example", BusinessName: "Native Shop"}, now)
		results <- err
	}()
	close(start)
	success := 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else if !errors.Is(err, onboarding.ErrSessionConsumed) && !errors.Is(err, merchantaccount.ErrIdentityConflict) {
			t.Fatalf("unexpected cross-channel race result: %v", err)
		}
	}
	if success != 1 {
		t.Fatalf("successful registrations=%d want 1", success)
	}
	for _, table := range []string{"users", "businesses", "business_memberships", "whatsapp_identities", "whatsapp_onboarding_sessions"} {
		count(t, pool, table, 1)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM whatsapp_onboarding_sessions`).Scan(&status); err != nil || status != "FIRST_PRODUCT_PENDING" {
		t.Fatalf("onboarding status=%s err=%v", status, err)
	}
}

func registrationTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(cfg.ConnConfig.Database), "test") {
		t.Fatal("dedicated test database required")
	}
	admin, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	b := make([]byte, 8)
	if _, err = rand.Read(b); err != nil {
		t.Fatal(err)
	}
	schema := "whatsapp_registration_it_" + hex.EncodeToString(b)
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE") })
	testCfg := cfg.Copy()
	testCfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, testCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err = database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}
