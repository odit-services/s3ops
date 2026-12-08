package s3client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	ionoscloud "github.com/ionos-cloud/sdk-go-object-storage"
	gonanoid "github.com/matoous/go-nanoid/v2"
	gopassword "github.com/sethvargo/go-password/password"
)

type IonosAdminClient struct {
	Client         *ionoscloud.APIClient
	HttpClient     *http.Client
	ApiUrl         string
	ApiToken       string
	S3GroupId      string
	ContractNumber string
}

type IonosUserListResponse struct {
	Id    string `json:"id"`
	Items []struct {
		Id   string `json:"id"`
		Type string `json:"type"`
		HRef string `json:"href"`
	} `json:"items"`
}

type IonosCreateUserRequest struct {
	Properties struct {
		Firstname     string `json:"firstname"`
		Lastname      string `json:"lastname"`
		Email         string `json:"email"`
		Administrator bool   `json:"administrator"`
		Password      string `json:"password"`
		Active        bool   `json:"active"`
	} `json:"properties"`
}

type IonosCreateUserResponse struct {
	Id string `json:"id"`
}

type IonosCreateUserS3KeyResponse struct {
	Id         string `json:"id"`
	Properties struct {
		SecretKey string `json:"secretKey"`
	} `json:"properties"`
}

func NewIonosAdminClient(endpoint string, accessKey string, secretKey string, apiToken string, tls bool, providerOptions map[string]string) (*IonosAdminClient, error) {
	client, err := GenerateIonosClient(endpoint, accessKey, secretKey)
	httpClient := &http.Client{}
	return &IonosAdminClient{
		Client:         client,
		HttpClient:     httpClient,
		ApiUrl:         "https://api.ionos.com/cloudapi/v6",
		ApiToken:       apiToken,
		S3GroupId:      providerOptions["s3GroupId"],
		ContractNumber: IonosContractNumberFromProviderOptions(providerOptions),
	}, err
}

func (c *IonosAdminClient) GetType() string {
	return "ionos"
}

func (c *IonosAdminClient) ListUsers() (IonosUserListResponse, error) {
	req, err := http.NewRequest("GET", c.ApiUrl+"/um/users?depth=1", nil)
	if err != nil {
		return IonosUserListResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err := c.HttpClient.Do(req)
	if err != nil {
		return IonosUserListResponse{}, err
	}

	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return IonosUserListResponse{}, errors.New("failed to fetch users: " + resp.Status)
	}

	var userList IonosUserListResponse
	if err := json.NewDecoder(resp.Body).Decode(&userList); err != nil {
		return IonosUserListResponse{}, err
	}
	return userList, nil
}

func (c *IonosAdminClient) UserExists(ctx context.Context, userId string) (bool, error) {
	if userId == "" {
		return false, nil
	}
	// Use a direct GET by ID instead of listing all users to avoid pagination
	// issues (the list endpoint only returns one page, which is insufficient
	// once thousands of users exist).
	req, err := http.NewRequest("GET", fmt.Sprintf("%s/um/users/%s", c.ApiUrl, userId), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err := c.HttpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, errors.New("failed to fetch user: " + resp.Status)
	}
	return true, nil
}

// CreateIonosUser creates the IAM user and returns its ID. This is the first step
// of a two-phase user creation. The caller should persist the returned ID before
// calling FinalizeIonosUser so that partial failures are recoverable.
func (c *IonosAdminClient) CreateIonosUser(name string) (string, error) {
	nanoid, err := gonanoid.Generate("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890", 5)
	if err != nil {
		return "", err
	}
	name = name + "-" + nanoid

	password, err := gopassword.Generate(64, 20, 0, true, true)
	if err != nil {
		return "", err
	}

	createUserRequest := IonosCreateUserRequest{
		Properties: struct {
			Firstname     string `json:"firstname"`
			Lastname      string `json:"lastname"`
			Email         string `json:"email"`
			Administrator bool   `json:"administrator"`
			Password      string `json:"password"`
			Active        bool   `json:"active"`
		}{
			Firstname:     name,
			Lastname:      name,
			Email:         name + "@s3.insfx.com",
			Administrator: false,
			Password:      password,
			Active:        true,
		},
	}
	reqBody, err := json.Marshal(createUserRequest)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest("POST", c.ApiUrl+"/um/users", bytes.NewBuffer(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err := c.HttpClient.Do(req)
	if err != nil {
		return "", err
	}

	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", errors.New("failed to create user: " + resp.Status)
	}

	var createUserResponse IonosCreateUserResponse
	if err := json.NewDecoder(resp.Body).Decode(&createUserResponse); err != nil {
		return "", err
	}
	time.Sleep(10 * time.Second) // Wait for user to be fully created

	return createUserResponse.Id, nil
}

// FinalizeIonosUser adds an already-created IAM user to the S3 group and provisions
// an S3 key. This is the second step of the two-phase creation flow and is safe to
// retry: if the user is already in the group the API will return a 422 which is
// treated as a success.
func (c *IonosAdminClient) FinalizeIonosUser(ctx context.Context, userId string) (string, string, error) {
	addToGroupBody := fmt.Sprintf(`{"id":"%s"}`, userId)

	req, err := http.NewRequest("POST", fmt.Sprintf("%s/um/groups/%s/users", c.ApiUrl, c.S3GroupId), bytes.NewBuffer([]byte(addToGroupBody)))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err := c.HttpClient.Do(req)
	if err != nil {
		return "", "", err
	}

	_ = resp.Body.Close()
	// 422 means the user is already in the group – treat as success.
	if resp.StatusCode < 200 || (resp.StatusCode >= 300 && resp.StatusCode != 422) {
		return "", "", errors.New("failed to add user to group: " + resp.Status + userId + " for group " + c.S3GroupId)
	}
	time.Sleep(10 * time.Second) // Wait for user to be fully added to group

	req, err = http.NewRequest("POST", fmt.Sprintf("%s/um/users/%s/s3keys", c.ApiUrl, userId), nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err = c.HttpClient.Do(req)
	if err != nil {
		return "", "", err
	}

	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", errors.New("failed to create s3key: " + resp.Status + " for user " + userId)
	}

	var createUserS3KeyResponse IonosCreateUserS3KeyResponse
	if err := json.NewDecoder(resp.Body).Decode(&createUserS3KeyResponse); err != nil {
		return "", "", err
	}

	return createUserS3KeyResponse.Id, createUserS3KeyResponse.Properties.SecretKey, nil
}

func (c *IonosAdminClient) MakeUser(ctx context.Context, name string) (string, string, string, error) {
	userId, err := c.CreateIonosUser(name)
	if err != nil {
		return "", "", "", err
	}

	accessKey, secretKey, err := c.FinalizeIonosUser(ctx, userId)
	if err != nil {
		return "", "", "", err
	}

	return userId, accessKey, secretKey, nil
}

// createS3Key provisions a new S3 key pair for the given IAM user.
func (c *IonosAdminClient) createS3Key(ctx context.Context, userId string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("%s/um/users/%s/s3keys", c.ApiUrl, userId), nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err := c.HttpClient.Do(req)
	if err != nil {
		return "", "", err
	}

	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", errors.New("failed to create s3key: " + resp.Status + " for user " + userId)
	}

	var createUserS3KeyResponse IonosCreateUserS3KeyResponse
	if err := json.NewDecoder(resp.Body).Decode(&createUserS3KeyResponse); err != nil {
		return "", "", err
	}

	return createUserS3KeyResponse.Id, createUserS3KeyResponse.Properties.SecretKey, nil
}

// deleteS3Key removes a single S3 key from the given IAM user. A 404 is
// treated as success so rotation stays idempotent when the old key was
// already removed externally.
func (c *IonosAdminClient) deleteS3Key(ctx context.Context, userId string, keyId string) error {
	req, err := http.NewRequestWithContext(ctx, "DELETE", fmt.Sprintf("%s/um/users/%s/s3keys/%s", c.ApiUrl, userId, keyId), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err := c.HttpClient.Do(req)
	if err != nil {
		return err
	}

	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("failed to delete s3key: " + resp.Status + " for user " + userId)
	}

	return nil
}

// ionosS3KeysResponse mirrors the collection returned by
// GET /um/users/{userId}/s3keys (only the key IDs are needed here).
type ionosS3KeysResponse struct {
	Items []struct {
		Id string `json:"id"`
	} `json:"items"`
}

// ListS3KeyIDs returns the IDs of all S3 keys of the given IAM user. It is
// used to detect keys that may have been orphaned by an interrupted rotation.
func (c *IonosAdminClient) ListS3KeyIDs(ctx context.Context, userId string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/um/users/%s/s3keys?depth=1", c.ApiUrl, userId), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err := c.HttpClient.Do(req)
	if err != nil {
		return nil, err
	}

	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errors.New("failed to list s3keys: " + resp.Status + " for user " + userId)
	}

	var keys ionosS3KeysResponse
	if err := json.NewDecoder(resp.Body).Decode(&keys); err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(keys.Items))
	for _, item := range keys.Items {
		if item.Id != "" {
			ids = append(ids, item.Id)
		}
	}
	return ids, nil
}

// ProvisionRotatedCredentials creates a new S3 key for the existing IONOS IAM
// user. The IAM user ID (identifier) is stable across rotation; the access
// key changes because IONOS S3 keys are immutable. The old key stays valid
// until RevokeOldCredentials runs. IONOS allows at most five keys per user,
// so provisioning fails if the quota is exhausted until stale keys are
// removed.
func (c *IonosAdminClient) ProvisionRotatedCredentials(ctx context.Context, identifier string, currentAccessKey string) (string, string, error) {
	if identifier == "" {
		return "", "", errors.New("ionos: missing user identifier for rotation")
	}

	return c.createS3Key(ctx, identifier)
}

// ActivateRotatedCredentials is a no-op for IONOS: the provisioned S3 key is
// active on creation.
func (c *IonosAdminClient) ActivateRotatedCredentials(ctx context.Context, identifier string, currentAccessKey string, newAccessKey string, newSecretKey string) error {
	return nil
}

// RevokeOldCredentials deletes the previous IONOS S3 key after the switch.
// A 404 is treated as success so retries stay idempotent when the old key was
// already removed. The caller persists the new key before revoking, so a
// revoke failure never loses track of the new credentials: the next retry
// resumes at revocation instead of provisioning another key.
func (c *IonosAdminClient) RevokeOldCredentials(ctx context.Context, identifier string, oldAccessKey string, newAccessKey string) error {
	if oldAccessKey == "" || oldAccessKey == newAccessKey {
		return nil
	}

	if err := c.deleteS3Key(ctx, identifier, oldAccessKey); err != nil {
		return fmt.Errorf("ionos: rotated to new s3key %s but failed to delete old s3key %s: %w", newAccessKey, oldAccessKey, err)
	}

	return nil
}

func (c *IonosAdminClient) RemoveUser(ctx context.Context, identifier string) error {
	req, err := http.NewRequest("DELETE", fmt.Sprintf("%s/um/users/%s", c.ApiUrl, identifier), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err := c.HttpClient.Do(req)
	if err != nil {
		return err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("failed to create user: " + resp.Status)
	}

	return nil
}

func (c *IonosAdminClient) PolicyExists(ctx context.Context, policyName string) (bool, error) {
	return true, nil
}

func (c *IonosAdminClient) MakePolicy(ctx context.Context, bucketname string, policy string) error {
	var policyObj ionoscloud.BucketPolicy
	if err := json.Unmarshal([]byte(policy), &policyObj); err != nil {
		return err
	}
	_, err := c.Client.PolicyApi.PutBucketPolicy(ctx, bucketname).BucketPolicy(policyObj).Execute()
	if err != nil {
		return fmt.Errorf("failed to create policy for bucket %s: %w", bucketname, err)
	}
	return nil
}

func (c *IonosAdminClient) UpdatePolicy(ctx context.Context, policyName string, policy string) error {
	return c.MakePolicy(ctx, policyName, policy)
}

func (c *IonosAdminClient) RemovePolicy(ctx context.Context, policyName string) error {
	return nil
}

func (c *IonosAdminClient) ApplyPolicyToUser(ctx context.Context, policyName string, accessKey string) error {
	return nil
}

// IonosContractNumberFromProviderOptions reads the IONOS contract number from
// the S3Server providerOptions. "contractNumber" is canonical; "contractId"
// and "contract" are accepted as aliases.
func IonosContractNumberFromProviderOptions(providerOptions map[string]string) string {
	for _, key := range []string{"contractNumber", "contractId", "contract", "contract_number"} {
		if v := strings.TrimSpace(providerOptions[key]); v != "" {
			return v
		}
	}
	return ""
}

// IonosContractUserID builds the Contract User ID used as Principal for
// contract-owned buckets: "<contractNumber>:<userUUID>".
// A userID that already contains a contract prefix is returned unchanged.
func IonosContractUserID(contractNumber, userID string) string {
	userID = strings.TrimSpace(userID)
	contractNumber = strings.TrimSpace(contractNumber)
	if userID == "" || contractNumber == "" {
		return userID
	}
	if strings.Contains(userID, ":") {
		return userID
	}
	return contractNumber + ":" + userID
}

type ionosContractsResponse struct {
	Items []struct {
		Properties struct {
			ContractNumber int64 `json:"contractNumber"`
		} `json:"properties"`
	} `json:"items"`
}

// ResolveContractNumber returns the configured contract number, or looks it up
// via GET /contracts when it is not configured. With multiple contracts an
// explicit providerOptions entry is required.
func (c *IonosAdminClient) ResolveContractNumber(ctx context.Context) (string, error) {
	if strings.TrimSpace(c.ContractNumber) != "" {
		return strings.TrimSpace(c.ContractNumber), nil
	}

	req, err := http.NewRequestWithContext(ctx, "GET", c.ApiUrl+"/contracts?depth=1", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.ApiToken)

	resp, err := c.HttpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("failed to fetch contracts: %s", resp.Status)
	}

	var contracts ionosContractsResponse
	if err := json.NewDecoder(resp.Body).Decode(&contracts); err != nil {
		return "", err
	}
	if len(contracts.Items) == 0 {
		return "", errors.New("no contracts found for token; set providerOptions.contractNumber on the S3Server")
	}
	if len(contracts.Items) > 1 {
		return "", errors.New("multiple contracts found; set providerOptions.contractNumber on the S3Server to select one")
	}
	return strconv.FormatInt(contracts.Items[0].Properties.ContractNumber, 10), nil
}
