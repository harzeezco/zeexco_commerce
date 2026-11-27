package services

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
)

const (
	NextStepAddFirstProduct   = "ADD_FIRST_PRODUCT"
	NextStepVerifyEmail       = "VERIFY_EMAIL"
	minimumPasswordCharacters = 8
	maximumPasswordBytes      = 72
)

var (
	ErrRegistrationRepositoryRequired = errors.New("registration repository is required")
	ErrPasswordHasherRequired         = errors.New("password hasher is required")
)

type RegisterCommand struct {
	RefreshSession             *models.RegistrationSession
	RegistrationChallengeToken string
	OnboardingToken            string
	FirstName                  string
	LastName                   string
	BusinessName               string
	Email                      string
	Password                   string
}

type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return e.Message
}

type RegistrationRepository interface {
	Register(context.Context, models.RegistrationInput) (*models.Registration, error)
}

type PasswordHasher interface {
	Hash(password string) (string, error)
}

type RegistrationJobNotifier interface {
	Notify()
}

// RegisterService preserves legacy email/password registration behavior for
// compatibility. Public merchant signup uses whatsappregistration.Service.
type RegisterService struct {
	repository RegistrationRepository
	hasher     PasswordHasher
	notifier   RegistrationJobNotifier
}

func (s *RegisterService) SetNotifier(notifier RegistrationJobNotifier) { s.notifier = notifier }

func NewRegisterService(
	repository RegistrationRepository,
	hasher PasswordHasher,
) (*RegisterService, error) {
	if repository == nil {
		return nil, ErrRegistrationRepositoryRequired
	}
	if hasher == nil {
		return nil, ErrPasswordHasherRequired
	}
	return &RegisterService{repository: repository, hasher: hasher}, nil
}

func (s *RegisterService) Register(
	ctx context.Context,
	command RegisterCommand,
) (*models.Registration, error) {
	input, err := s.Prepare(command)
	if err != nil {
		return nil, err
	}

	registration, err := s.repository.Register(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("persist registration: %w", err)
	}
	if s.notifier != nil {
		s.notifier.Notify()
	}
	return registration, nil
}

// Prepare applies legacy email/password validation and hashing without persisting.
func (s *RegisterService) Prepare(command RegisterCommand) (models.RegistrationInput, error) {
	normalized, err := normalizeRegistration(command)
	if err != nil {
		return models.RegistrationInput{}, err
	}
	var onboardingHash []byte
	if command.OnboardingToken != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(command.OnboardingToken)
		if err != nil || len(decoded) != 32 {
			return models.RegistrationInput{}, models.ErrOnboardingInvalid
		}
		digest := sha256.Sum256([]byte(command.OnboardingToken))
		onboardingHash = digest[:]
	}

	passwordHash, err := s.hasher.Hash(command.Password)
	if err != nil {
		return models.RegistrationInput{}, fmt.Errorf("hash registration password: %w", err)
	}

	return models.RegistrationInput{
		OnboardingTokenHash: onboardingHash,
		FirstName:           normalized.FirstName,
		LastName:            normalized.LastName,
		BusinessName:        normalized.BusinessName,
		Email:               normalized.Email,
		PasswordHash:        passwordHash,
	}, nil
}

func normalizeRegistration(command RegisterCommand) (RegisterCommand, error) {
	command.FirstName = normalizeName(command.FirstName)
	command.LastName = normalizeName(command.LastName)
	command.BusinessName = normalizeName(command.BusinessName)
	command.Email = normalizeEmail(command.Email)

	if command.FirstName == "" {
		return RegisterCommand{}, validationError("first_name", "first name is required")
	}
	if utf8.RuneCountInString(command.FirstName) > 100 {
		return RegisterCommand{}, validationError("first_name", "first name must be 100 characters or fewer")
	}
	if command.LastName == "" {
		return RegisterCommand{}, validationError("last_name", "last name is required")
	}
	if utf8.RuneCountInString(command.LastName) > 100 {
		return RegisterCommand{}, validationError("last_name", "last name must be 100 characters or fewer")
	}
	if command.BusinessName == "" {
		return RegisterCommand{}, validationError("business_name", "business name is required")
	}
	if utf8.RuneCountInString(command.BusinessName) > 200 {
		return RegisterCommand{}, validationError("business_name", "business name must be 200 characters or fewer")
	}
	if len(command.Email) > 255 || !validEmail(command.Email) {
		return RegisterCommand{}, validationError("email", "email address is invalid")
	}
	if utf8.RuneCountInString(command.Password) < minimumPasswordCharacters {
		return RegisterCommand{}, validationError("password", "Password must be at least 8 characters")
	}
	if len(command.Password) > maximumPasswordBytes {
		return RegisterCommand{}, validationError("password", "Password must be 72 bytes or fewer")
	}
	var hasLetter, hasNumber, hasSymbol bool
	for _, character := range command.Password {
		hasLetter = hasLetter || unicode.IsLetter(character)
		hasNumber = hasNumber || unicode.IsDigit(character)
		hasSymbol = hasSymbol || unicode.IsPunct(character) || unicode.IsSymbol(character)
	}
	if !hasLetter || !hasNumber || !hasSymbol {
		return RegisterCommand{}, validationError("password", "Password must contain at least one letter (uppercase or lowercase), one number, and one symbol")
	}

	return command, nil
}

func normalizeEmail(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func normalizeName(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

func validEmail(value string) bool {
	if value == "" {
		return false
	}
	parsed, err := mail.ParseAddress(value)
	return err == nil && parsed.Address == value
}

func validationError(field, message string) error {
	return &ValidationError{Field: field, Message: message}
}
