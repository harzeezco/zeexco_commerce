package whatsappregistration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/controllers"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/security"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/services"
	"github.com/harzeezco/zeexco_commerce/internal/platform/httpapi"
)

type sessionRegistrar struct {
	APIService
	command services.RegisterCommand
	err     error
	calls   int
}

func (s *sessionRegistrar) Register(_ context.Context, command services.RegisterCommand) (*models.Registration, error) {
	s.calls++
	s.command = command
	if s.err != nil {
		return nil, s.err
	}
	if err := command.RefreshSession.IssueAccessToken("registered-user"); err != nil {
		return nil, err
	}
	return &models.Registration{User: models.User{ID: "registered-user"}}, nil
}

type sessionTokens struct {
	err    error
	userID string
}

func (s *sessionTokens) Mint(id string) (string, error)        { s.userID = id; return "signed-access", s.err }
func (*sessionTokens) Verify(string) (models.Principal, error) { return models.Principal{}, nil }
func (*sessionTokens) Lifetime() time.Duration                 { return 15 * time.Minute }

func TestRegistrationCreatesWebSessionOnlyAfterSuccessfulProofAndCommit(t *testing.T) {
	for _, proof := range []string{`"registration_challenge_token":"proof"`, `"onboarding_token":"invitation"`} {
		for _, outcome := range []string{"success", "invalid proof", "signing failure", "commit failure", "wrong origin"} {
			t.Run(proof+outcome, func(t *testing.T) {
				s := &sessionRegistrar{}
				tokens := &sessionTokens{}
				want := 201
				switch outcome {
				case "invalid proof":
					s.err = ErrInvalidProof
					want = 400
				case "signing failure":
					tokens.err = errors.New("signing unavailable")
					want = 500
				case "commit failure":
					s.err = errors.New("commit failed")
					want = 500
				case "wrong origin":
					want = 403
				}
				c := NewController(s)
				c.SetWebSession(tokens, controllers.SessionCookieConfig{AccessName: "access", Name: "refresh", Path: "/api/v1/auth", Secure: true, SameSite: http.SameSiteLaxMode, Lifetime: 24 * time.Hour})
				r := httptest.NewRequest("POST", "/api/v1/auth/register", strings.NewReader(`{`+proof+`,"first_name":"Ada","last_name":"Example","business_name":"Shop"}`))
				r.Header.Set("Origin", "https://app.example")
				if outcome == "wrong origin" {
					r.Header.Set("Origin", "https://untrusted.example")
				}
				w := httptest.NewRecorder()
				httpapi.RequireOrigin("https://app.example", http.HandlerFunc(c.Register)).ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
				cookies := w.Result().Cookies()
				if want != 201 {
					if len(cookies) != 0 {
						t.Fatal("failed signup set cookies")
					}
					if outcome == "wrong origin" && s.calls != 0 {
						t.Fatal("untrusted origin reached registration")
					}
					return
				}
				if len(cookies) != 2 || tokens.userID != "registered-user" {
					t.Fatal("missing authenticated session")
				}
				for _, cookie := range cookies {
					if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
						t.Fatal("unsafe cookie flags")
					}
					if cookie.Name == "access" && (cookie.Path != "/" || cookie.Value != "signed-access") {
						t.Fatal("incorrect access cookie")
					}
					if cookie.Name == "refresh" && (cookie.Path != "/api/v1/auth" || string(security.HashRefreshToken(cookie.Value)) != string(s.command.RefreshSession.TokenHash)) {
						t.Fatal("refresh cookie not bound to persisted hash")
					}
					if strings.Contains(w.Body.String(), cookie.Value) {
						t.Fatal("credential leaked in JSON")
					}
				}
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("signup response can be cached")
				}
			})
		}
	}
}
