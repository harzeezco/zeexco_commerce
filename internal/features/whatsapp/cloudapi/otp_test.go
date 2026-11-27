package cloudapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthenticationOTPTemplateAndProviderIdentity(t *testing.T) {
	for _, tt := range []struct {
		name, response string
		ok             bool
	}{
		{"valid", `{"contacts":[{"input":"2348012345678","wa_id":"provider-owned-id"}],"messages":[{"id":"wamid"}]}`, true},
		{"missing identity", `{"messages":[{"id":"wamid"}]}`, false},
		{"blank identity", `{"contacts":[{"input":"2348012345678","wa_id":"  "}],"messages":[{"id":"wamid"}]}`, false},
		{"ambiguous identity", `{"contacts":[{"input":"2348012345678","wa_id":"first"},{"input":"2348012345678","wa_id":"second"}],"messages":[{"id":"wamid"}]}`, false},
		{"wrong recipient", `{"contacts":[{"input":"other-number","wa_id":"provider-id"}],"messages":[{"id":"wamid"}]}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var payload map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&payload)
				_, _ = io.WriteString(w, tt.response)
			}))
			defer server.Close()
			var logs bytes.Buffer
			client, err := NewClient(ClientConfig{AccessToken: "test-token", PhoneNumberID: "123", APIVersion: "v99.0", BaseURL: server.URL, Logger: log.New(&logs, "", 0)})
			if err != nil {
				t.Fatal(err)
			}
			id, err := client.SendAuthenticationOTP(context.Background(), "2348012345678", "012345", "configured_auth_template", "en_US")
			if (err == nil) != tt.ok || (tt.ok && id != "provider-owned-id") {
				t.Fatalf("id=%q err=%v", id, err)
			}
			if payload["type"] != "template" {
				t.Fatal("OTP sent as a free-form message")
			}
			template := payload["template"].(map[string]any)
			if template["name"] != "configured_auth_template" || template["language"].(map[string]any)["code"] != "en_US" {
				t.Fatal("template configuration ignored")
			}
			components := template["components"].([]any)
			if len(components) != 2 {
				t.Fatal("expected body and copy-code button")
			}
			for _, component := range components {
				if component.(map[string]any)["parameters"].([]any)[0].(map[string]any)["text"] != "012345" {
					t.Fatal("OTP parameter missing")
				}
			}
			if strings.Contains(logs.String(), "012345") {
				t.Fatal("OTP leaked in logs")
			}
		})
	}
}

func TestAuthenticationOTPProviderErrorsNeverLogSecrets(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"Invalid code 012345","type":"012345","code":100,"error_subcode":33,"error_data":{"details":"012345"},"fbtrace_id":"012345"}}`)
	}))
	defer server.Close()
	var logs bytes.Buffer
	client, err := NewClient(ClientConfig{AccessToken: "test-token", PhoneNumberID: "123", APIVersion: "v99.0", BaseURL: server.URL, Logger: log.New(&logs, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SendAuthenticationOTP(context.Background(), "2348012345678", "012345", "auth_template", "en_US"); err == nil {
		t.Fatal("provider failure accepted")
	}
	if strings.Contains(logs.String(), "012345") || strings.Contains(logs.String(), "test-token") {
		t.Fatal("authentication secret leaked in provider diagnostics")
	}
	if !strings.Contains(logs.String(), "provider_code=100") {
		t.Fatal("safe diagnostic missing")
	}
}
