package s3client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRustfsRotateCredentialsKeepsAccessKey(t *testing.T) {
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

	newAccessKey, newSecretKey, err := client.RotateCredentials(t.Context(), accessKey, accessKey)
	if err != nil {
		t.Fatal(err)
	}
	if newAccessKey != accessKey {
		t.Fatalf("expected stable access key %q, got %q", accessKey, newAccessKey)
	}
	if newSecretKey == "" || newSecretKey != gotSecretKey {
		t.Fatalf("expected rotated secret to match request, got %q", newSecretKey)
	}
	if !strings.Contains(gotQuery, "accessKey="+accessKey) {
		t.Fatalf("expected accessKey query param, got %q", gotQuery)
	}
}

func TestRustfsRotateCredentialsFailsOnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer server.Close()

	client, err := NewRustfsAdminClient("unused", "admin-access-key", "admin-secret-key", false, map[string]string{"consoleEndpoint": server.URL})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := client.RotateCredentials(t.Context(), "ak", "ak"); err == nil {
		t.Fatal("expected error for HTTP 500")
	}
}

func TestIonosRotateCredentialsCreatesAndDeletes(t *testing.T) {
	const (
		userID      = "user-123"
		oldKeyID    = "old-key-id"
		newKeyID    = "new-key-id"
		newSecret   = "new-secret-key"
		deleteCalls = 1
	)

	var deletedKey string
	var postCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/um/users/"+userID+"/s3keys":
			postCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"` + newKeyID + `","properties":{"secretKey":"` + newSecret + `"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/um/users/"+userID+"/s3keys/"+oldKeyID:
			deletedKey = oldKeyID
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := &IonosAdminClient{
		HttpClient: server.Client(),
		ApiUrl:     server.URL,
		ApiToken:   "test-token",
	}

	gotAccessKey, gotSecretKey, err := client.RotateCredentials(t.Context(), userID, oldKeyID)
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
	if deletedKey != oldKeyID {
		t.Fatalf("expected old key %q to be deleted, got %q", oldKeyID, deletedKey)
	}
	if deleteCalls != 1 {
		t.Fatalf("expected %d delete calls", deleteCalls)
	}
}

func TestIonosRotateCredentialsDeleteMissingOldKeyIsIgnored(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"new-key","properties":{"secretKey":"new-secret"}}`))
		case http.MethodDelete:
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := &IonosAdminClient{
		HttpClient: server.Client(),
		ApiUrl:     server.URL,
		ApiToken:   "test-token",
	}

	if _, _, err := client.RotateCredentials(t.Context(), "user-123", "gone-key"); err != nil {
		t.Fatalf("expected 404 on old key delete to be ignored, got: %v", err)
	}
}

func TestIonosRotateCredentialsFailsWithoutIdentifier(t *testing.T) {
	client := &IonosAdminClient{
		HttpClient: http.DefaultClient,
		ApiUrl:     "http://127.0.0.1:1",
		ApiToken:   "token",
	}

	if _, _, err := client.RotateCredentials(t.Context(), "", "some-key"); err == nil {
		t.Fatal("expected error for missing identifier")
	}
}
