package s3client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMinioProvisionKeepsAccessKey(t *testing.T) {
	client, err := NewMinioAdminClient("unused", "admin", "secret", false)
	if err != nil {
		t.Fatal(err)
	}

	newAK, newSK, err := client.ProvisionRotatedCredentials(t.Context(), "identifier", "current-ak")
	if err != nil {
		t.Fatal(err)
	}
	if newAK != "current-ak" {
		t.Fatalf("expected stable access key, got %q", newAK)
	}
	if newSK == "" {
		t.Fatal("expected non-empty secret key")
	}

	// Provisioning is side-effect free: each call generates a fresh secret.
	_, newSK2, err := client.ProvisionRotatedCredentials(t.Context(), "identifier", "current-ak")
	if err != nil {
		t.Fatal(err)
	}
	if newSK2 == newSK {
		t.Fatal("expected fresh secret on each provision call")
	}
}

func TestMinioProvisionFallsBackToIdentifier(t *testing.T) {
	client, err := NewMinioAdminClient("unused", "admin", "secret", false)
	if err != nil {
		t.Fatal(err)
	}

	newAK, _, err := client.ProvisionRotatedCredentials(t.Context(), "identifier-ak", "")
	if err != nil {
		t.Fatal(err)
	}
	if newAK != "identifier-ak" {
		t.Fatalf("expected identifier fallback, got %q", newAK)
	}
}

func TestMinioRevokeIsNoop(t *testing.T) {
	client, err := NewMinioAdminClient("unused", "admin", "secret", false)
	if err != nil {
		t.Fatal(err)
	}

	if err := client.RevokeOldCredentials(t.Context(), "identifier", "old-ak", "new-ak"); err != nil {
		t.Fatalf("expected no-op revoke, got: %v", err)
	}
}

func TestRustfsProvisionKeepsAccessKey(t *testing.T) {
	client, err := NewRustfsAdminClient("unused", "admin-access-key", "admin-secret-key", false, map[string]string{"consoleEndpoint": "http://unused"})
	if err != nil {
		t.Fatal(err)
	}

	newAK, newSK, err := client.ProvisionRotatedCredentials(t.Context(), "stable-access-key", "stable-access-key")
	if err != nil {
		t.Fatal(err)
	}
	if newAK != "stable-access-key" {
		t.Fatalf("expected stable access key, got %q", newAK)
	}
	if len(newSK) != 40 {
		t.Fatalf("expected 40 char secret, got %d", len(newSK))
	}
}

func TestRustfsActivateRotatesSecret(t *testing.T) {
	const accessKey = "stable-access-key"

	var gotQuery, gotSecretKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/rustfs/admin/v3/update-service-account" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		gotQuery = r.URL.RawQuery

		var request rustfsUpdateServiceAccountReq
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if request.NewSecretKey == nil || *request.NewSecretKey == "" {
			t.Fatal("expected newSecretKey in rotation request")
		}
		if len(*request.NewSecretKey) != 40 {
			t.Fatalf("expected 40 char secret, got %d", len(*request.NewSecretKey))
		}
		gotSecretKey = *request.NewSecretKey
		if request.NewExpiration != rustfsNeverExpires {
			t.Fatalf("expected expiration %q, got %q", rustfsNeverExpires, request.NewExpiration)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client, err := NewRustfsAdminClient("unused", "admin-access-key", "admin-secret-key", false, map[string]string{"consoleEndpoint": server.URL})
	if err != nil {
		t.Fatal(err)
	}

	// Activate is idempotent: retrying with the same values repeats the same update.
	for range 2 {
		if err := client.ActivateRotatedCredentials(t.Context(), accessKey, accessKey, accessKey, "0123456789012345678901234567890123456789"); err != nil {
			t.Fatal(err)
		}
	}
	if gotSecretKey != "0123456789012345678901234567890123456789" {
		t.Fatalf("expected rotated secret to match request, got %q", gotSecretKey)
	}
	if !strings.Contains(gotQuery, "accessKey="+accessKey) {
		t.Fatalf("expected accessKey query param, got %q", gotQuery)
	}
}

func TestRustfsActivateFailsOnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer server.Close()

	client, err := NewRustfsAdminClient("unused", "admin-access-key", "admin-secret-key", false, map[string]string{"consoleEndpoint": server.URL})
	if err != nil {
		t.Fatal(err)
	}

	if err := client.ActivateRotatedCredentials(t.Context(), "ak", "ak", "ak", "secret"); err == nil {
		t.Fatal("expected error for HTTP 500")
	}
}

func TestRustfsRevokeIsNoop(t *testing.T) {
	client, err := NewRustfsAdminClient("unused", "admin-access-key", "admin-secret-key", false, map[string]string{"consoleEndpoint": "http://unused"})
	if err != nil {
		t.Fatal(err)
	}

	if err := client.RevokeOldCredentials(t.Context(), "ak", "old-ak", "new-ak"); err != nil {
		t.Fatalf("expected no-op revoke, got: %v", err)
	}
}

func TestIonosProvisionCreatesKey(t *testing.T) {
	const (
		userID    = "user-123"
		newKeyID  = "new-key-id"
		newSecret = "new-secret-key"
	)

	var postCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/um/users/"+userID+"/s3keys" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		postCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"` + newKeyID + `","properties":{"secretKey":"` + newSecret + `"}}`))
	}))
	defer server.Close()

	client := &IonosAdminClient{
		HttpClient: server.Client(),
		ApiUrl:     server.URL,
		ApiToken:   "test-token",
	}

	gotAccessKey, gotSecretKey, err := client.ProvisionRotatedCredentials(t.Context(), userID, "old-key-id")
	if err != nil {
		t.Fatal(err)
	}
	if gotAccessKey != newKeyID {
		t.Fatalf("expected new access key %q, got %q", newKeyID, gotAccessKey)
	}
	if gotSecretKey != newSecret {
		t.Fatalf("expected new secret %q, got %q", newSecret, gotSecretKey)
	}
	if postCalls != 1 {
		t.Fatalf("expected 1 create call, got %d", postCalls)
	}
}

func TestIonosListS3KeyIDs(t *testing.T) {
	const userID = "user-123"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/um/users/"+userID+"/s3keys" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Fatalf("expected Bearer auth header, got %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"key-1"},{"id":"key-2"},{"id":""}]}`))
	}))
	defer server.Close()

	client := &IonosAdminClient{
		HttpClient: server.Client(),
		ApiUrl:     server.URL,
		ApiToken:   "test-token",
	}

	ids, err := client.ListS3KeyIDs(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != "key-1" || ids[1] != "key-2" {
		t.Fatalf("unexpected key IDs: %q", ids)
	}
}

func TestIonosListS3KeyIDsFailsOnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := &IonosAdminClient{
		HttpClient: server.Client(),
		ApiUrl:     server.URL,
		ApiToken:   "test-token",
	}

	if _, err := client.ListS3KeyIDs(t.Context(), "user-123"); err == nil {
		t.Fatal("expected error for HTTP 500")
	}
}

func TestIonosProvisionFailsWithoutIdentifier(t *testing.T) {
	client := &IonosAdminClient{
		HttpClient: http.DefaultClient,
		ApiUrl:     "http://127.0.0.1:1",
		ApiToken:   "token",
	}

	if _, _, err := client.ProvisionRotatedCredentials(t.Context(), "", "some-key"); err == nil {
		t.Fatal("expected error for missing identifier")
	}
}

func TestIonosActivateIsNoop(t *testing.T) {
	client := &IonosAdminClient{
		HttpClient: http.DefaultClient,
		ApiUrl:     "http://127.0.0.1:1",
		ApiToken:   "token",
	}

	// No HTTP call is made: the provisioned key is active on creation.
	if err := client.ActivateRotatedCredentials(t.Context(), "user-123", "old-key", "new-key", "secret"); err != nil {
		t.Fatalf("expected no-op activate, got: %v", err)
	}
}

func TestIonosRevokeDeletesOldKey(t *testing.T) {
	const (
		userID   = "user-123"
		oldKeyID = "old-key-id"
	)

	var deleteCalls int
	var deletedKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/um/users/"+userID+"/s3keys/"+oldKeyID {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		deleteCalls++
		deletedKey = oldKeyID
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	client := &IonosAdminClient{
		HttpClient: server.Client(),
		ApiUrl:     server.URL,
		ApiToken:   "test-token",
	}

	if err := client.RevokeOldCredentials(t.Context(), userID, oldKeyID, "new-key-id"); err != nil {
		t.Fatal(err)
	}
	if deleteCalls != 1 {
		t.Fatalf("expected 1 delete call, got %d", deleteCalls)
	}
	if deletedKey != oldKeyID {
		t.Fatalf("expected old key %q to be deleted, got %q", oldKeyID, deletedKey)
	}
}

func TestIonosRevokeMissingOldKeyIsIgnored(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := &IonosAdminClient{
		HttpClient: server.Client(),
		ApiUrl:     server.URL,
		ApiToken:   "test-token",
	}

	if err := client.RevokeOldCredentials(t.Context(), "user-123", "gone-key", "new-key"); err != nil {
		t.Fatalf("expected 404 on old key delete to be ignored, got: %v", err)
	}
}

func TestIonosRevokeSkipsIdenticalKeys(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	client := &IonosAdminClient{
		HttpClient: server.Client(),
		ApiUrl:     server.URL,
		ApiToken:   "test-token",
	}

	// No HTTP call when there is nothing to revoke.
	if err := client.RevokeOldCredentials(t.Context(), "user-123", "same-key", "same-key"); err != nil {
		t.Fatalf("expected no-op, got: %v", err)
	}
	if err := client.RevokeOldCredentials(t.Context(), "user-123", "", "new-key"); err != nil {
		t.Fatalf("expected no-op, got: %v", err)
	}
}

func TestIonosRevokeErrorKeepsNewKeyIdentity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := &IonosAdminClient{
		HttpClient: server.Client(),
		ApiUrl:     server.URL,
		ApiToken:   "test-token",
	}

	err := client.RevokeOldCredentials(t.Context(), "user-123", "old-key", "new-key")
	if err == nil {
		t.Fatal("expected error for HTTP 500")
	}
	// The error names both keys so the caller can resume at revocation
	// with the persisted new credentials instead of provisioning again.
	if !strings.Contains(err.Error(), "old-key") || !strings.Contains(err.Error(), "new-key") {
		t.Fatalf("expected error to name both keys, got: %v", err)
	}
}
