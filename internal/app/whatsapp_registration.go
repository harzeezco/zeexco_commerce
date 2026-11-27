package app

import (
	"github.com/harzeezco/zeexco_commerce/internal/config"
	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/whatsappregistration"
	"github.com/harzeezco/zeexco_commerce/internal/features/whatsapp/flows"
	"github.com/harzeezco/zeexco_commerce/internal/features/whatsapp/onboarding"
)

func newWhatsAppFlowActionHandler(service *onboarding.Service) *flows.ActionHandler {
	// A nil *Service wrapped in a Registrar interface is not a nil interface.
	// Keep health checks available without exposing a panicking registration path.
	if service == nil {
		return flows.NewActionHandler(nil)
	}
	return flows.NewActionHandler(service)
}

func loadWhatsAppOTPConfig(cfg config.Config) (whatsappregistration.Config, error) {
	var result whatsappregistration.Config
	var err error
	result.HMACSecret, err = decodeBase64Key(cfg.WhatsAppOTPHMACSecretBase64, "WHATSAPP_OTP_HMAC_SECRET_BASE64")
	if err != nil {
		return result, err
	}
	result.TemplateName = cfg.WhatsAppOTPTemplateName
	result.TemplateLanguage = cfg.WhatsAppOTPTemplateLanguage
	result.OTPTTL, err = positiveDuration("WHATSAPP_OTP_TTL", cfg.WhatsAppOTPTTL)
	if err != nil {
		return result, err
	}
	result.ProofTTL, err = positiveDuration("WHATSAPP_OTP_PROOF_TTL", cfg.WhatsAppOTPProofTTL)
	if err != nil {
		return result, err
	}
	result.ResendInterval, err = positiveDuration("WHATSAPP_OTP_RESEND_INTERVAL", cfg.WhatsAppOTPResendInterval)
	if err != nil {
		return result, err
	}
	result.MaxAttempts, err = positiveInteger("WHATSAPP_OTP_MAX_ATTEMPTS", cfg.WhatsAppOTPMaxAttempts)
	if err != nil {
		return result, err
	}
	result.MaxRequestsPerHour, err = positiveInteger("WHATSAPP_OTP_MAX_REQUESTS_PER_HOUR", cfg.WhatsAppOTPMaxRequestsPerHour)
	return result, err
}
