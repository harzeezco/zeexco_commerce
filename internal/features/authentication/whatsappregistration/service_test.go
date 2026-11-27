package whatsappregistration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/services"
	"github.com/harzeezco/zeexco_commerce/internal/features/whatsapp/onboarding"
)

type fakeRepository struct {
	challenge                  Challenge
	cfg                        Config
	createErr, verifyErr       error
	input                      models.RegistrationInput
	proof                      []byte
	provider                   string
	verifyCalls, registerCalls int
}

func (f *fakeRepository) Create(_ context.Context, c Challenge, _ time.Time, cfg Config) error {
	f.challenge = c
	f.cfg = cfg
	return f.createErr
}
func (f *fakeRepository) Delivery(_ context.Context, _ string, p string, _ time.Time) error {
	f.provider = p
	return nil
}
func (f *fakeRepository) Verify(_ context.Context, _ string, hash []byte, _ time.Time, _ time.Duration, derive func(Challenge) []byte) error {
	f.proof = hash
	f.verifyCalls++
	return f.verifyErr
}
func (f *fakeRepository) Register(_ context.Context, hash []byte, in models.RegistrationInput, _ time.Time) (*models.Registration, error) {
	f.proof = hash
	f.input = in
	f.registerCalls++
	return &models.Registration{}, nil
}

type fakeDelivery struct {
	phone, code, name, language string
	calls                       int
	err                         error
	id                          string
}

func (f *fakeDelivery) SendAuthenticationOTP(_ context.Context, p, c, n, l string) (string, error) {
	f.phone, f.code, f.name, f.language = p, c, n, l
	f.calls++
	if f.id != "" {
		return f.id, f.err
	}
	return "meta-recipient-id", f.err
}

type fakeOnboarding struct {
	token string
	input onboarding.RegisterCommand
	calls int
}

func (f *fakeOnboarding) Complete(_ context.Context, token string, in onboarding.RegisterCommand) (onboarding.Completion, error) {
	f.token = token
	f.input = in
	f.calls++
	return onboarding.Completion{}, nil
}
func testConfig() Config {
	return Config{HMACSecret: []byte("test-only-secret-32-bytes-minimum!"), TemplateName: "auth_template", TemplateLanguage: "en_US", OTPTTL: 5 * time.Minute, ProofTTL: 10 * time.Minute, ResendInterval: time.Minute, MaxAttempts: 5, MaxRequestsPerHour: 5}
}
func testService(t *testing.T) (*Service, *fakeRepository, *fakeDelivery) {
	t.Helper()
	r, d := &fakeRepository{}, &fakeDelivery{}
	s, err := NewService(r, d, nil, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC) }
	return s, r, d
}

func TestRequestGeneratesKeyedExpiringChallengeAndTemplateDelivery(t *testing.T) {
	s, r, d := testService(t)
	c, err := s.Request(context.Background(), "+234 (801) 234-5678")
	if err != nil {
		t.Fatal(err)
	}
	if c.Phone != "+2348012345678" || !models.IsUUID(c.ID) || !c.ExpiresAt.Equal(s.now().Add(5*time.Minute)) || len(d.code) != 6 || d.phone != "2348012345678" || d.name != "auth_template" || r.provider != "meta-recipient-id" {
		t.Fatal("challenge or delivery binding incorrect")
	}
	if len(r.challenge.Digest) != 32 || string(r.challenge.Digest) == d.code {
		t.Fatal("raw OTP stored")
	}
	plain := sha256.Sum256([]byte(d.code))
	if string(plain[:]) == string(c.Digest) {
		t.Fatal("OTP stored using an unkeyed digest")
	}
	if string(s.digest(c, d.code)) != string(c.Digest) {
		t.Fatal("OTP digest not purpose/challenge bound")
	}
	c.ID = "different-challenge"
	if string(s.digest(c, d.code)) == string(r.challenge.Digest) {
		t.Fatal("digest replayable across challenges")
	}
}

func TestNewServiceFailsClosedForMissingOrUnsafeConfiguration(t *testing.T) {
	for _, mutate := range []func(*Config){
		func(c *Config) { c.TemplateName = "" }, func(c *Config) { c.TemplateLanguage = "" },
		func(c *Config) { c.TemplateName = "  " }, func(c *Config) { c.TemplateLanguage = "\t" },
		func(c *Config) { c.HMACSecret = nil }, func(c *Config) { c.MaxAttempts = 1000 },
		func(c *Config) { c.OTPTTL = time.Hour }, func(c *Config) { c.ProofTTL = time.Hour },
		func(c *Config) { c.ResendInterval = time.Second }, func(c *Config) { c.MaxRequestsPerHour = 1000 },
	} {
		cfg := testConfig()
		mutate(&cfg)
		if _, err := NewService(&fakeRepository{}, &fakeDelivery{}, nil, cfg); err == nil {
			t.Fatal("unsafe OTP configuration accepted")
		}
	}
}
func TestRequestValidationLimitsAndDeliveryFailure(t *testing.T) {
	for _, number := range []string{"", "08012345678", "+012345678", "+123", "+234abc123456", "+1234567890123456"} {
		s, _, d := testService(t)
		if _, err := s.Request(context.Background(), number); !errors.Is(err, ErrInvalidNumber) || d.calls != 0 {
			t.Fatal("malformed number accepted")
		}
	}
	s, r, d := testService(t)
	r.createErr = ErrRateLimited
	if _, err := s.Request(context.Background(), "+2348012345678"); !errors.Is(err, ErrRateLimited) || d.calls != 0 {
		t.Fatal("rate limit did not prevent sending")
	}
	r.createErr = nil
	d.err = errors.New("sensitive provider error")
	if _, err := s.Request(context.Background(), "+2348012345678"); !errors.Is(err, ErrDelivery) || strings.Contains(err.Error(), "sensitive") {
		t.Fatal("unsafe delivery error")
	}
}
func TestVerifyReturnsSeparateProofAndDoesNotCreateAccount(t *testing.T) {
	s, r, _ := testService(t)
	token, err := s.Verify(context.Background(), "12345678-1234-1234-1234-123456789012", "012345")
	if err != nil || len(token) != 43 || r.registerCalls != 0 {
		t.Fatal("verification contract failed")
	}
	hash := sha256.Sum256([]byte(token))
	if string(hash[:]) != string(r.proof) {
		t.Fatal("proof not stored as digest")
	}
	r.verifyErr = ErrInvalidOTP
	if token, err = s.Verify(context.Background(), "12345678-1234-1234-1234-123456789012", "012345"); token != "" || !errors.Is(err, ErrInvalidOTP) {
		t.Fatal("failure returned registration proof")
	}
}
func TestRegistrationRequiresOneProofAndNormalizesOptionalContact(t *testing.T) {
	s, r, _ := testService(t)
	token, _ := randomToken()
	valid := services.RegisterCommand{RegistrationChallengeToken: token, FirstName: " Ada ", LastName: " Example ", BusinessName: " My Shop "}
	valid.RefreshSession = &models.RegistrationSession{}
	for _, email := range []string{"", " CONTACT@Example.com "} {
		valid.Email = email
		if _, err := s.Register(context.Background(), valid); err != nil || r.input.PasswordHash != "" || r.input.FirstName != "Ada" {
			t.Fatal("passwordless registration failed")
		}
		if r.input.RefreshSession != valid.RefreshSession {
			t.Fatal("OTP registration dropped server-owned session")
		}
	}
	for _, command := range []services.RegisterCommand{{FirstName: "A"}, {RegistrationChallengeToken: "forged", FirstName: "A"}, {RegistrationChallengeToken: token, OnboardingToken: token}, {RegistrationChallengeToken: token, Password: "hidden-password"}} {
		if _, err := s.Register(context.Background(), command); err == nil {
			t.Fatal("untrusted registration accepted")
		}
	}
	valid.Email = "invalid"
	if _, err := s.Register(context.Background(), valid); err == nil {
		t.Fatal("invalid optional email accepted")
	}
	native := &fakeOnboarding{}
	s.SetOnboardingRegistrar(native)
	valid.Email = ""
	valid.RegistrationChallengeToken = ""
	valid.OnboardingToken = "trusted-onboarding-token"
	if _, err := s.Register(context.Background(), valid); err != nil || native.calls != 1 || native.input.Email != "" {
		t.Fatal("trusted onboarding path failed")
	}
	if native.input.RefreshSession != valid.RefreshSession {
		t.Fatal("invitation registration dropped server-owned session")
	}
}
func TestControllerNeverExposesOTPAndRejectsSelectedIdentity(t *testing.T) {
	s, _, d := testService(t)
	c := NewController(s)
	w := httptest.NewRecorder()
	c.Request(w, httptest.NewRequest("POST", "/api/v1/auth/whatsapp-otp/request", strings.NewReader(`{"whatsapp_number":"+2348012345678"}`)))
	if w.Code != 202 || strings.Contains(w.Body.String(), d.code) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("OTP leaked or request failed")
	}
	for _, body := range []string{`{"phone":"+2348012345678","otp_verified":true}`, `{"password":"hidden"}`, `{"provider_user_id":"forged"}`} {
		w = httptest.NewRecorder()
		c.Register(w, httptest.NewRequest("POST", "/api/v1/auth/register", strings.NewReader(body)))
		if w.Code != 400 {
			t.Fatal("client selected identity accepted")
		}
	}
	for _, email := range []string{`null`, `"contact@example.com"`} {
		token, _ := randomToken()
		body := `{"registration_challenge_token":"` + token + `","first_name":"A","last_name":"B","business_name":"Shop","email":` + email + `}`
		w = httptest.NewRecorder()
		c.Register(w, httptest.NewRequest("POST", "/api/v1/auth/register", strings.NewReader(body)))
		var result map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		if w.Code != 201 || result["next_step"] != "ADD_FIRST_PRODUCT" {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
}

func TestControllerReportsActualRateLimitWait(t *testing.T) {
	s, r, _ := testService(t)
	r.createErr = &RateLimitError{RetryAfter: 5*time.Minute + time.Millisecond}
	w := httptest.NewRecorder()
	NewController(s).Request(w, httptest.NewRequest("POST", "/api/v1/auth/whatsapp-otp/request", strings.NewReader(`{"whatsapp_number":"+2348012345678"}`)))
	if w.Code != 429 || w.Header().Get("Retry-After") != "301" {
		t.Fatalf("status=%d retry=%s", w.Code, w.Header().Get("Retry-After"))
	}
}
