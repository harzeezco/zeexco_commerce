package whatsappregistration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/controllers"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/merchantaccount"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/schemas"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/security"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/services"
	"github.com/harzeezco/zeexco_commerce/internal/features/whatsapp/onboarding"
)

type APIService interface {
	Request(context.Context, string) (Challenge, error)
	Verify(context.Context, string, string) (string, error)
	Register(context.Context, services.RegisterCommand) (*models.Registration, error)
}
type Controller struct {
	service APIService
	tokens  services.AccessTokenService
	cookie  controllers.SessionCookieConfig
}

func NewController(service APIService) *Controller { return &Controller{service: service} }

// SetWebSession enables automatic login after proof-backed browser registration.
func (c *Controller) SetWebSession(tokens services.AccessTokenService, cookie controllers.SessionCookieConfig) {
	c.tokens, c.cookie = tokens, cookie
}

func decode(w http.ResponseWriter, r *http.Request, dst any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON")
	}
	return nil
}
func respond(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func badBody(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	code, message := "INVALID_JSON", "Request body must be a single valid JSON object with supported fields."
	var oversized *http.MaxBytesError
	if errors.As(err, &oversized) {
		status = http.StatusRequestEntityTooLarge
		code = "REQUEST_TOO_LARGE"
		message = "Request body exceeds 16 KiB."
	}
	respond(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func failure(w http.ResponseWriter, err error) {
	status, code, message := 500, "REGISTRATION_FAILED", "The request could not be completed."
	var validation *merchantaccount.ValidationError
	switch {
	case errors.As(err, &validation):
		status, code, message = 400, "VALIDATION_ERROR", validation.Message
	case errors.Is(err, ErrInvalidNumber):
		status, code, message = 400, "INVALID_WHATSAPP_NUMBER", err.Error()
	case errors.Is(err, ErrRateLimited):
		status, code, message = 429, "RATE_LIMITED", err.Error()
		seconds := 60
		var limited *RateLimitError
		if errors.As(err, &limited) {
			seconds = max(1, int((limited.RetryAfter+time.Second-1)/time.Second))
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
	case errors.Is(err, ErrDelivery):
		status, code, message = 503, "OTP_DELIVERY_UNAVAILABLE", "Verification delivery is unavailable. Please try later."
	case errors.Is(err, ErrInvalidOTP):
		status, code, message = 400, "OTP_INVALID", err.Error()
	case errors.Is(err, ErrInvalidProof), errors.Is(err, onboarding.ErrInvalidSession), errors.Is(err, onboarding.ErrMalformedToken), errors.Is(err, onboarding.ErrSessionConsumed), errors.Is(err, onboarding.ErrSessionExpired):
		status, code, message = 400, "REGISTRATION_PROOF_INVALID", ErrInvalidProof.Error()
	case errors.Is(err, merchantaccount.ErrIdentityConflict), errors.Is(err, models.ErrEmailAlreadyRegistered):
		status, code, message = 409, "ACCOUNT_CONFLICT", "Registration cannot be completed with these details. Use your existing account or different contact details."
	}
	respond(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func (c *Controller) Request(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Phone string `json:"whatsapp_number"`
	}
	if err := decode(w, r, &body); err != nil {
		badBody(w, err)
		return
	}
	result, err := c.service.Request(r.Context(), body.Phone)
	if err != nil {
		failure(w, err)
		return
	}
	respond(w, 202, map[string]any{"challenge_id": result.ID, "expires_at": result.ExpiresAt, "message": "If this number can receive WhatsApp verification, a code has been requested."})
}
func (c *Controller) Verify(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID  string `json:"challenge_id"`
		OTP string `json:"otp"`
	}
	if err := decode(w, r, &body); err != nil {
		badBody(w, err)
		return
	}
	proof, err := c.service.Verify(r.Context(), body.ID, body.OTP)
	if err != nil {
		failure(w, err)
		return
	}
	respond(w, 200, map[string]string{"registration_challenge_token": proof})
}
func (c *Controller) Register(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token           string `json:"registration_challenge_token"`
		OnboardingToken string `json:"onboarding_token"`
		FirstName       string `json:"first_name"`
		LastName        string `json:"last_name"`
		BusinessName    string `json:"business_name"`
		Email           string `json:"email"`
	}
	if err := decode(w, r, &body); err != nil {
		badBody(w, err)
		return
	}
	var session *models.RegistrationSession
	var authentication services.AuthenticationResult
	if c.tokens != nil {
		raw, hash, err := security.NewRefreshToken()
		if err != nil {
			failure(w, err)
			return
		}
		now := time.Now().UTC()
		authentication.RefreshToken = raw
		authentication.ExpiresIn = int64(c.tokens.Lifetime().Seconds())
		session = &models.RegistrationSession{
			RefreshSessionInput: models.RefreshSessionInput{TokenHash: hash, CreatedAt: now, ExpiresAt: now.Add(c.cookie.Lifetime)},
			IssueAccessToken: func(userID string) error {
				var err error
				authentication.AccessToken, err = c.tokens.Mint(userID)
				return err
			},
		}
	}
	result, err := c.service.Register(r.Context(), services.RegisterCommand{RefreshSession: session, RegistrationChallengeToken: body.Token, OnboardingToken: body.OnboardingToken, FirstName: body.FirstName, LastName: body.LastName, BusinessName: body.BusinessName, Email: body.Email})
	if err != nil {
		failure(w, err)
		return
	}
	if session != nil {
		controllers.SetSessionCookies(w, authentication, c.cookie)
	}
	respond(w, 201, schemas.WhatsAppRegisterResponse{
		User:     schemas.RegisteredUser{ID: result.User.ID, FirstName: result.User.FirstName, LastName: result.User.LastName, Email: result.User.Email, Status: string(result.User.Status)},
		Business: schemas.RegisteredBusiness{ID: result.Business.ID, Name: result.Business.Name, Status: string(result.Business.Status)}, NextStep: "ADD_FIRST_PRODUCT",
	})
}
