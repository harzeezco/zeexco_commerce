package app

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/harzeezco/zeexco_commerce/internal/config"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/controllers"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/routes"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/services"
	"github.com/harzeezco/zeexco_commerce/internal/platform/httpapi"
)

// Exercise CORS and CSRF together: publishing 8080 as 8002 must not change
// the frontend origin, and rejection must happen before authentication.
func TestLoginOriginWithPublishedAPIPort(t *testing.T) {
	t.Setenv("PUBLIC_FRONTEND_BASE_URL", "http://localhost:3000")
	t.Setenv("WHATSAPP_ONBOARDING_PUBLIC_BASE_URL", "https://legacy.example")
	cfg := config.Load()
	origin, err := normalizeHTTPOrigin(cfg.PublicFrontendBaseURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, origin string
		loginErr     error
		status       int
		code         string
		calls        int
	}{
		{"missing", "", nil, 403, "CSRF_ORIGIN_REJECTED", 0},
		{"wrong scheme", "https://localhost:3000", nil, 403, "", 0},
		{"API host port", "http://localhost:8002", nil, 403, "", 0},
		{"container port", "http://localhost:8080", nil, 403, "", 0},
		{"wrong hostname", "http://127.0.0.1:3000", nil, 403, "", 0},
		{"trailing slash", "http://localhost:3000/", nil, 403, "", 0},
		{"null", "null", nil, 403, "", 0},
		{"invalid credentials", origin, services.ErrInvalidCredentials, 401, "INVALID_CREDENTIALS", 1},
		{"pending verification", origin, services.ErrEmailVerificationRequired, 403, "EMAIL_VERIFICATION_REQUIRED", 1},
		{"active fixture", origin, nil, 200, "", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := &originLoginService{err: test.loginErr}
			controller := controllers.NewAuthenticationController(service, controllers.SessionCookieConfig{
				AccessName: "zeexco_access", Name: "zeexco_refresh", Path: "/api/v1/auth",
				Secure: true, SameSite: http.SameSiteLaxMode, Lifetime: time.Hour,
			})
			metrics := httpapi.NewMetrics()
			mux := http.NewServeMux()
			mux.Handle(routes.LoginUser, httpapi.RateLimit(httpapi.NewLimiter(10, time.Minute), "login", metrics,
				httpapi.RequireOrigin(origin, http.HandlerFunc(controller.Login))))
			handler, err := newCORSHandler(mux, cfg.PublicFrontendBaseURL)
			if err != nil {
				t.Fatal(err)
			}
			handler = httpapi.RequestMiddleware(handler, metrics, log.New(io.Discard, "", 0))
			request := httptest.NewRequest(http.MethodPost, "http://localhost:8002/api/v1/auth/login",
				strings.NewReader(`{"email":"fixture@example.invalid","password":"fixture-password"}`))
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status || service.calls != test.calls {
				t.Fatalf("status=%d calls=%d, want status=%d calls=%d", response.Code, service.calls, test.status, test.calls)
			}
			if test.code != "" {
				var body struct {
					Error struct{ Code string } `json:"error"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Error.Code != test.code {
					t.Fatalf("expected structured error %s", test.code)
				}
			} else if test.status == 403 && response.Body.String() != "Forbidden\n" {
				t.Fatal("expected CORS rejection before the login handler")
			}
			if test.origin == origin {
				if response.Header().Get("Access-Control-Allow-Origin") != origin || response.Header().Get("Access-Control-Allow-Credentials") != "true" {
					t.Fatal("missing credentialed CORS headers for the configured frontend")
				}
			} else if response.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("untrusted origin received CORS permission")
			}
			cookies := response.Result().Cookies()
			if test.status != 200 && len(cookies) != 0 {
				t.Fatal("failed login issued cookies")
			}
			if test.status == 200 {
				if len(cookies) != 2 {
					t.Fatal("successful login did not issue both session cookies")
				}
				for _, cookie := range cookies {
					if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
						t.Fatal("successful login weakened session cookie flags")
					}
				}
			}
		})
	}
}

type originLoginService struct {
	err   error
	calls int
}

func (s *originLoginService) Login(context.Context, services.LoginCommand) (services.AuthenticationResult, error) {
	s.calls++
	return services.AuthenticationResult{AccessToken: "fixture-access", RefreshToken: "fixture-refresh", ExpiresIn: 900}, s.err
}

func (*originLoginService) Refresh(context.Context, string) (services.AuthenticationResult, error) {
	panic("unexpected refresh")
}

func (*originLoginService) Logout(context.Context, string) error { panic("unexpected logout") }

func (*originLoginService) Me(context.Context, models.Principal) (models.UserContext, error) {
	panic("unexpected current-user lookup")
}
