package config

import (
	"strings"
	"testing"
)

func TestHostAuthValidationAndLookup(t *testing.T) {
	t.Setenv("TEST_HOST_TOKEN_A", "host-token-a")
	t.Setenv("TEST_HOST_SUBJECT_A", "account-1")
	t.Setenv("TEST_HOST_TOKEN_B", "host-token-b")
	t.Setenv("TEST_HOST_SUBJECT_B", "account-2")

	auth, err := NewHostAuth(map[string]V2HostSettings{
		"host-a": {HostID: "host-a", TokenEnv: "TEST_HOST_TOKEN_A", SubjectEnv: "TEST_HOST_SUBJECT_A"},
	})
	if err != nil {
		t.Fatalf("NewHostAuth: %v", err)
	}
	hostID, digest := auth.Lookup("host-token-a")
	if hostID != "host-a" || digest != SubjectDigest("host-a", "account-1") {
		t.Fatalf("Lookup = %q %q", hostID, digest)
	}
	if strings.Contains(digest, "account-1") {
		t.Fatal("subject digest must not contain plaintext subject")
	}
	if h, d := auth.Lookup("host-token-b"); h != "" || d != "" {
		t.Fatalf("unknown token matched %q %q", h, d)
	}
	if auth.HasToken("host-token-b") || !auth.HasToken("host-token-a") {
		t.Fatal("HasToken mismatch")
	}
}

func TestHostAuthRejectsMissingOrDuplicateCredentials(t *testing.T) {
	t.Setenv("TEST_HOST_TOKEN_A", "same-token")
	t.Setenv("TEST_HOST_TOKEN_B", "same-token")
	t.Setenv("TEST_HOST_SUBJECT_A", "account-1")
	t.Setenv("TEST_HOST_SUBJECT_B", "account-2")
	_, err := NewHostAuth(map[string]V2HostSettings{
		"host-a": {HostID: "host-a", TokenEnv: "TEST_HOST_TOKEN_A", SubjectEnv: "TEST_HOST_SUBJECT_A"},
		"host-b": {HostID: "host-b", TokenEnv: "TEST_HOST_TOKEN_B", SubjectEnv: "TEST_HOST_SUBJECT_B"},
	})
	if err == nil {
		t.Fatal("duplicate host tokens must be rejected")
	}

	t.Setenv("TEST_HOST_TOKEN_C", "")
	_, err = NewHostAuth(map[string]V2HostSettings{
		"host-c": {HostID: "host-c", TokenEnv: "TEST_HOST_TOKEN_C", SubjectEnv: "TEST_HOST_SUBJECT_A"},
	})
	if err == nil {
		t.Fatal("empty host token must be rejected")
	}

	t.Setenv("TEST_HOST_TOKEN_D", "token-d")
	t.Setenv("TEST_HOST_SUBJECT_D", "   ")
	_, err = NewHostAuth(map[string]V2HostSettings{
		"host-d": {HostID: "host-d", TokenEnv: "TEST_HOST_TOKEN_D", SubjectEnv: "TEST_HOST_SUBJECT_D"},
	})
	if err == nil {
		t.Fatal("blank subject must be rejected")
	}

	_, err = NewHostAuth(map[string]V2HostSettings{
		"host-e": {HostID: "host-e", TokenEnv: "TEST_HOST_TOKEN_D"},
	})
	if err == nil {
		t.Fatal("missing subject_env must be rejected")
	}
}
