package runengine

import (
	"errors"
	"strings"
	"testing"
)

func TestPublicFailureMessageKeepsProviderReason(t *testing.T) {
	got := publicFailureMessage(errors.New("error, status code: 401, status: 401 Unauthorized, message: Authentication Fails, Your api key: ****1496 is invalid"))
	if !strings.Contains(got, "401") || !strings.Contains(got, "Authentication Fails") {
		t.Fatalf("lost provider reason: %q", got)
	}
}

func TestPublicFailureMessageRedactsSecrets(t *testing.T) {
	secret := "v1.super-secret.ticket"
	got := publicFailureMessage(errors.New("provider saw "+secret), secret)
	if strings.Contains(got, secret) || !strings.Contains(got, "[redacted]") {
		t.Fatalf("secret leak: %q", got)
	}
}

func TestPublicFailureMessageEmpty(t *testing.T) {
	if publicFailureMessage(nil) != "" {
		t.Fatal("nil should be empty")
	}
}
