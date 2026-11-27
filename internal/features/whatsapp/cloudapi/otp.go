package cloudapi

import (
	"context"
	"errors"
	"strings"
)

// SendAuthenticationOTP requires a pre-approved AUTHENTICATION copy-code template.
// The provider-returned wa_id, not the submitted phone string, binds the identity.
func (c *Client) SendAuthenticationOTP(ctx context.Context, phone, code, name, language string) (string, error) {
	if name == "" || language == "" {
		return "", errors.New("WhatsApp authentication template configuration is required")
	}
	if len(code) != 6 || strings.IndexFunc(code, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "", errors.New("invalid authentication code format")
	}
	parameter := []map[string]string{{"type": "text", "text": code}}
	result, err := c.sendPayload(ctx, map[string]any{
		"messaging_product": "whatsapp", "to": phone, "type": "template",
		"template": map[string]any{
			"name": name, "language": map[string]string{"code": language},
			"components": []map[string]any{
				{"type": "body", "parameters": parameter},
				{"type": "button", "sub_type": "url", "index": "0", "parameters": parameter},
			},
		},
	}, "send_authentication_template")
	if err != nil {
		return "", err
	}
	if len(result.Contacts) != 1 || result.Contacts[0].Input != phone {
		return "", ErrMalformedResponse
	}
	identity := result.Contacts[0].WhatsAppID
	if identity == "" || strings.TrimSpace(identity) != identity || len(identity) > 255 {
		return "", ErrMalformedResponse
	}
	return identity, nil
}
