package whatsappregistration

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/merchantaccount"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/services"
	"github.com/harzeezco/zeexco_commerce/internal/features/whatsapp/onboarding"
)

var (
	ErrInvalidNumber = errors.New("use an international WhatsApp number with country code")
	ErrRateLimited   = errors.New("please wait before requesting another code")
	ErrInvalidOTP    = errors.New("verification code is invalid or unavailable")
	ErrInvalidProof  = errors.New("registration proof is invalid, expired or consumed")
	ErrDelivery      = errors.New("WhatsApp verification delivery is unavailable")
)

type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string { return ErrRateLimited.Error() }
func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

type Config struct {
	HMACSecret                       []byte
	TemplateName, TemplateLanguage   string
	OTPTTL, ProofTTL, ResendInterval time.Duration
	MaxAttempts, MaxRequestsPerHour  int
}

type Challenge struct {
	ID, Phone   string
	Digest      []byte
	ExpiresAt   time.Time
	MaxAttempts int
}

type Repository interface {
	Create(context.Context, Challenge, time.Time, Config) error
	Delivery(context.Context, string, string, time.Time) error
	Verify(context.Context, string, []byte, time.Time, time.Duration, func(Challenge) []byte) error
	Register(context.Context, []byte, models.RegistrationInput, time.Time) (*models.Registration, error)
}

type OTPDelivery interface {
	SendAuthenticationOTP(context.Context, string, string, string, string) (string, error)
}
type OnboardingRegistrar interface {
	Complete(context.Context, string, onboarding.RegisterCommand) (onboarding.Completion, error)
}

type Service struct {
	repository Repository
	delivery   OTPDelivery
	onboarding OnboardingRegistrar
	config     Config
	now        func() time.Time
}

func NewService(repository Repository, delivery OTPDelivery, native OnboardingRegistrar, cfg Config) (*Service, error) {
	cfg.TemplateName = strings.TrimSpace(cfg.TemplateName)
	cfg.TemplateLanguage = strings.TrimSpace(cfg.TemplateLanguage)
	if repository == nil || delivery == nil || len(cfg.HMACSecret) < 32 || cfg.TemplateName == "" || cfg.TemplateLanguage == "" ||
		cfg.OTPTTL <= 0 || cfg.OTPTTL > 10*time.Minute || cfg.ProofTTL <= 0 || cfg.ProofTTL > 30*time.Minute || cfg.ResendInterval < 30*time.Second || cfg.ResendInterval > time.Hour ||
		cfg.MaxAttempts < 1 || cfg.MaxAttempts > 10 || cfg.MaxRequestsPerHour < 1 || cfg.MaxRequestsPerHour > 20 {
		return nil, errors.New("WhatsApp OTP requires a 32-byte HMAC secret, authentication template, language and bounded limits")
	}
	cfg.HMACSecret = append([]byte(nil), cfg.HMACSecret...)
	return &Service{repository: repository, delivery: delivery, onboarding: native, config: cfg, now: time.Now}, nil
}

func NormalizeNumber(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	var b strings.Builder
	for _, r := range raw {
		if r == ' ' || r == '-' || r == '(' || r == ')' {
			continue
		}
		b.WriteRune(r)
	}
	number := b.String()
	if len(number) < 8 || len(number) > 16 || number[0] != '+' || number[1] < '1' || number[1] > '9' {
		return "", ErrInvalidNumber
	}
	for _, r := range number[1:] {
		if r < '0' || r > '9' {
			return "", ErrInvalidNumber
		}
	}
	return number, nil
}

func (s *Service) digest(c Challenge, code string) []byte {
	mac := hmac.New(sha256.New, s.config.HMACSecret)
	mac.Write([]byte("REGISTRATION\x00" + c.ID + "\x00" + c.Phone + "\x00" + code))
	return mac.Sum(nil)
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *Service) Request(ctx context.Context, raw string) (Challenge, error) {
	phone, err := NormalizeNumber(raw)
	if err != nil {
		return Challenge{}, err
	}
	b := make([]byte, 16)
	if _, err = rand.Read(b); err != nil {
		return Challenge{}, err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	id := fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return Challenge{}, err
	}
	code := fmt.Sprintf("%06d", n.Int64())
	now := s.now().UTC()
	c := Challenge{ID: id, Phone: phone, ExpiresAt: now.Add(s.config.OTPTTL), MaxAttempts: s.config.MaxAttempts}
	c.Digest = s.digest(c, code)
	if err = s.repository.Create(ctx, c, now, s.config); err != nil {
		return Challenge{}, err
	}
	providerID, err := s.delivery.SendAuthenticationOTP(ctx, strings.TrimPrefix(phone, "+"), code, s.config.TemplateName, s.config.TemplateLanguage)
	if err != nil || strings.TrimSpace(providerID) == "" {
		_ = s.repository.Delivery(context.Background(), id, "", s.now().UTC())
		return Challenge{}, ErrDelivery
	}
	if err = s.repository.Delivery(ctx, id, providerID, s.now().UTC()); err != nil {
		return Challenge{}, ErrDelivery
	}
	return c, nil
}

func (s *Service) Verify(ctx context.Context, id, code string) (string, error) {
	if !models.IsUUID(id) || len(code) != 6 || strings.IndexFunc(code, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "", ErrInvalidOTP
	}
	proof, err := randomToken()
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(proof))
	err = s.repository.Verify(ctx, id, hash[:], s.now().UTC(), s.config.ProofTTL, func(c Challenge) []byte { return s.digest(c, code) })
	if err != nil {
		return "", err
	}
	return proof, nil
}

// Register implements the existing browser registrar boundary. Identity fields
// can only come from an opaque proof or a signed-webhook onboarding session.
func (s *Service) Register(ctx context.Context, command services.RegisterCommand) (*models.Registration, error) {
	if command.Password != "" || (command.OnboardingToken == "") == (command.RegistrationChallengeToken == "") {
		return nil, ErrInvalidProof
	}
	input, err := merchantaccount.Normalize(models.RegistrationInput{RefreshSession: command.RefreshSession, FirstName: command.FirstName, LastName: command.LastName, BusinessName: command.BusinessName, Email: command.Email})
	if err != nil {
		return nil, err
	}
	if command.OnboardingToken != "" {
		if s.onboarding == nil {
			return nil, ErrInvalidProof
		}
		result, err := s.onboarding.Complete(ctx, command.OnboardingToken, onboarding.RegisterCommand{RefreshSession: input.RefreshSession, FirstName: input.FirstName, LastName: input.LastName, BusinessName: input.BusinessName, Email: input.Email})
		if err != nil {
			return nil, err
		}
		return &result.Registration, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(command.RegistrationChallengeToken)
	if err != nil || len(raw) != 32 {
		return nil, ErrInvalidProof
	}
	hash := sha256.Sum256([]byte(command.RegistrationChallengeToken))
	return s.repository.Register(ctx, hash[:], input, s.now().UTC())
}

func (s *Service) SetOnboardingRegistrar(registrar OnboardingRegistrar) { s.onboarding = registrar }
