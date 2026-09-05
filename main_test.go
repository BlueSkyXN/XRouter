package main

import (
	"slices"
	"testing"
)

func TestUnauthenticatedProviderCredentialNamesOnlyLoadedKeys(t *testing.T) {
	t.Setenv("XROUTER_TEST_PROVIDER_KEY", "loaded")
	t.Setenv("XROUTER_TEST_EMPTY_PROVIDER_KEY", "")

	// Phase 0: 凭据现在在 Accounts 中，而不是 Providers 中
	cfg := Config{
		Accounts: map[string]UpstreamAccountSpec{
			"empty":  {Credential: CredentialRef{Env: "XROUTER_TEST_EMPTY_PROVIDER_KEY"}},
			"inline": {Credential: CredentialRef{Value: "inline"}},
			"loaded": {Credential: CredentialRef{Env: "XROUTER_TEST_PROVIDER_KEY"}},
			"none":   {},
		},
	}

	got := unauthenticatedProviderCredentialNames(cfg)
	want := []string{"inline", "loaded"}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected account credential names: got %v want %v", got, want)
	}
}
