package app

import (
	"context"
	"errors"
	"testing"

	"github.com/harzeezco/zeexco_commerce/internal/features/whatsapp/flows"
)

func TestFlowWithoutOnboardingSupportsHealthCheckAndRejectsRegistration(t *testing.T) {
	handler := newWhatsAppFlowActionHandler(nil)
	if _, err := handler.Handle(context.Background(), []byte(`{"version":"3.0","action":"ping"}`)); err != nil {
		t.Fatal(err)
	}
	_, err := handler.Handle(context.Background(), []byte(`{"version":"3.0","action":"data_exchange","screen":"REGISTRATION","flow_token":"token","data":{"first_name":"Ada","last_name":"Example","business_name":"Shop"}}`))
	if !errors.Is(err, flows.ErrRegistrationUnavailable) {
		t.Fatalf("registration without onboarding returned %v", err)
	}
}
