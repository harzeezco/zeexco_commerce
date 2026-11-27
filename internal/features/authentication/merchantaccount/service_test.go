package merchantaccount

import (
	"errors"
	"testing"

	"github.com/harzeezco/zeexco_commerce/internal/features/authentication/models"
)

func TestNormalizeRejectsPostgresNULCharacters(t *testing.T) {
	for _, field := range []string{"first_name", "last_name", "business_name"} {
		t.Run(field, func(t *testing.T) {
			input := models.RegistrationInput{FirstName: "Ada", LastName: "Example", BusinessName: "Shop"}
			switch field {
			case "first_name":
				input.FirstName = "Ada\x00"
			case "last_name":
				input.LastName = "Example\x00"
			case "business_name":
				input.BusinessName = "Shop\x00"
			}
			_, err := Normalize(input)
			var validation *ValidationError
			if !errors.As(err, &validation) || validation.Field != field {
				t.Fatalf("expected validation for %s, got %v", field, err)
			}
		})
	}
}
