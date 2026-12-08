package mocks

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/odit-services/s3ops/api/v1alpha1"
	s3client "github.com/odit-services/s3ops/internal/services/s3client"
)

type S3ClientFactoryMocked struct {
	S3ClientMockEnv *S3ClientMockEnv
	S3ClientMockSpy *S3ClientMockSpy
}

type S3ClientMockEnv struct {
	ValidEndpoints   []string
	ValidCredentials []v1alpha1.S3ServerAuthSpec
	ExistingBuckets  []string
	ExistingUsers    []string
	ExistingPolicies []string
}

type S3ClientMockSpy struct {
	HealthCheckCalled       int
	IsOnlineCalled          int
	BucketExistsCalled      int
	MakeBucketCalled        int
	RemoveBucketCalled      int
	MakeUserCalled          int
	UserExistsCalled        int
	RemoveUserCalled        int
	ProvisionCalled         int
	ActivateCalled          int
	RevokeCalled            int
	// LastRevokeOldAccessKey and LastRevokeNewAccessKey record the arguments
	// of the most recent RevokeOldCredentials call.
	LastRevokeOldAccessKey string
	LastRevokeNewAccessKey string
	// RevokeErr, when non-nil, is returned by RevokeOldCredentials to
	// simulate a backend revocation failure.
	RevokeErr error
	PolicyExistsCalled      int
	MakePolicyCalled        int
	UpdatePolicyCalled      int
	RemovePolicyCalled      int
	ApplyPolicyToUserCalled int
}

type S3Credentials struct {
	AccessKey string
	SecretKey string
}

func (f *S3ClientFactoryMocked) NewClient(s3Server v1alpha1.S3Server) (s3client.S3Client, error) {
	return &S3ClientMocked{
		S3ClientMockEnv: f.S3ClientMockEnv,
		S3ClientMockSpy: f.S3ClientMockSpy,
		Endpoint:        s3Server.Spec.Endpoint,
		Options: &minio.Options{
			Creds:  credentials.NewStaticV4(s3Server.Spec.Auth.AccessKey, s3Server.Spec.Auth.SecretKey, ""),
			Secure: s3Server.Spec.TLS,
		},
	}, nil
}
func (f *S3ClientFactoryMocked) NewAdminClient(s3Server v1alpha1.S3Server) (s3client.S3AdminClient, error) {
	return &S3AdminClientMocked{
		S3ClientMockEnv: f.S3ClientMockEnv,
		S3ClientMockSpy: f.S3ClientMockSpy,
		Endpoint:        s3Server.Spec.Endpoint,
		AccessKey:       s3Server.Spec.Auth.AccessKey,
		SecretKey:       s3Server.Spec.Auth.SecretKey,
	}, nil
}

type S3ClientMocked struct {
	S3ClientMockEnv *S3ClientMockEnv
	S3ClientMockSpy *S3ClientMockSpy
	Endpoint        string
	Options         *minio.Options
}

func (c *S3ClientMocked) CheckServerValid() bool {
	if !slices.Contains(c.S3ClientMockEnv.ValidEndpoints, c.Endpoint) {
		log.Printf("Invalid endpoint %s", c.Endpoint)
		return false
	}

	credValue, _ := c.Options.Creds.GetWithContext(&credentials.CredContext{})
	if !slices.ContainsFunc(c.S3ClientMockEnv.ValidCredentials, func(cred v1alpha1.S3ServerAuthSpec) bool {
		return cred.AccessKey == credValue.AccessKeyID && cred.SecretKey == credValue.SecretAccessKey
	}) {
		log.Printf("Invalid credentials %s, %s for endpoint %s", credValue.AccessKeyID, credValue.SecretAccessKey, c.Endpoint)
		return false
	}
	return true
}

func (c *S3ClientMocked) HealthCheck(time.Duration) (context.CancelFunc, error) {
	c.S3ClientMockSpy.HealthCheckCalled++
	return nil, nil
}

func (c *S3ClientMocked) IsOnline() bool {
	c.S3ClientMockSpy.IsOnlineCalled++
	return c.CheckServerValid()
}

func (c *S3ClientMocked) BucketExists(ctx context.Context, name string) (bool, error) {
	c.S3ClientMockSpy.BucketExistsCalled++
	if !c.CheckServerValid() {
		return false, fmt.Errorf("invalid server")
	}
	return slices.Contains(c.S3ClientMockEnv.ExistingBuckets, name), nil
}

func (c *S3ClientMocked) MakeBucket(context.Context, string, minio.MakeBucketOptions) error {
	c.S3ClientMockSpy.MakeBucketCalled++
	if !c.CheckServerValid() {
		return fmt.Errorf("invalid server")
	}
	return nil
}

func (c *S3ClientMocked) RemoveBucket(context.Context, string) error {
	c.S3ClientMockSpy.RemoveBucketCalled++
	if !c.CheckServerValid() {
		return fmt.Errorf("invalid server")
	}
	return nil
}

type S3AdminClientMocked struct {
	S3ClientMockEnv *S3ClientMockEnv
	S3ClientMockSpy *S3ClientMockSpy
	Endpoint        string
	AccessKey       string
	SecretKey       string
}

func (c *S3AdminClientMocked) GetType() string {
	return "mocked"
}

func (c *S3AdminClientMocked) CheckServerValid() bool {
	if !slices.Contains(c.S3ClientMockEnv.ValidEndpoints, c.Endpoint) {
		log.Printf("Invalid endpoint %s", c.Endpoint)
		return false
	}

	if !slices.ContainsFunc(c.S3ClientMockEnv.ValidCredentials, func(cred v1alpha1.S3ServerAuthSpec) bool {
		return cred.AccessKey == c.AccessKey && cred.SecretKey == c.SecretKey
	}) {
		log.Printf("Invalid credentials %s, %s for endpoint %s", c.AccessKey, c.SecretKey, c.Endpoint)
		return false
	}
	return true
}

func (c *S3AdminClientMocked) UserExists(ctx context.Context, accessKey string) (bool, error) {
	c.S3ClientMockSpy.UserExistsCalled++
	if !c.CheckServerValid() {
		return false, fmt.Errorf("invalid server")
	}
	userExists := slices.Contains(c.S3ClientMockEnv.ExistingUsers, accessKey)
	log.Printf("Checking if user exists %s with result %v", accessKey, userExists)
	return userExists, nil
}

func (c *S3AdminClientMocked) MakeUser(ctx context.Context, accessKey string) (string, string, string, error) {
	c.S3ClientMockSpy.MakeUserCalled++
	if !c.CheckServerValid() {
		return "", "", "", fmt.Errorf("invalid server")
	}
	userExists := slices.Contains(c.S3ClientMockEnv.ExistingUsers, accessKey)
	if userExists {
		return "", "", "", fmt.Errorf("user already exists: %s", accessKey)
	}
	return accessKey, accessKey, "mocked-secret-key", nil
}

func (c *S3AdminClientMocked) RemoveUser(ctx context.Context, accessKey string) error {
	c.S3ClientMockSpy.RemoveUserCalled++
	if !c.CheckServerValid() {
		return fmt.Errorf("invalid server")
	}
	userExists := slices.Contains(c.S3ClientMockEnv.ExistingUsers, accessKey)
	if !userExists {
		return fmt.Errorf("user does not exist")
	}
	return nil
}

func (c *S3AdminClientMocked) ProvisionRotatedCredentials(ctx context.Context, identifier string, currentAccessKey string) (string, string, error) {
	c.S3ClientMockSpy.ProvisionCalled++
	if !c.CheckServerValid() {
		return "", "", fmt.Errorf("invalid server")
	}
	accessKey := currentAccessKey
	if accessKey == "" {
		accessKey = identifier
	}
	if accessKey == "" {
		return "", "", fmt.Errorf("missing identifier for rotation")
	}
	return accessKey, "mocked-rotated-secret-key", nil
}

func (c *S3AdminClientMocked) ActivateRotatedCredentials(ctx context.Context, identifier string, currentAccessKey string, newAccessKey string, newSecretKey string) error {
	c.S3ClientMockSpy.ActivateCalled++
	if !c.CheckServerValid() {
		return fmt.Errorf("invalid server")
	}
	return nil
}

func (c *S3AdminClientMocked) RevokeOldCredentials(ctx context.Context, identifier string, oldAccessKey string, newAccessKey string) error {
	c.S3ClientMockSpy.RevokeCalled++
	c.S3ClientMockSpy.LastRevokeOldAccessKey = oldAccessKey
	c.S3ClientMockSpy.LastRevokeNewAccessKey = newAccessKey
	if !c.CheckServerValid() {
		return fmt.Errorf("invalid server")
	}
	return c.S3ClientMockSpy.RevokeErr
}

func (c *S3AdminClientMocked) PolicyExists(ctx context.Context, policyName string) (bool, error) {
	c.S3ClientMockSpy.PolicyExistsCalled++
	if !c.CheckServerValid() {
		return false, fmt.Errorf("invalid server")
	}
	return slices.Contains(c.S3ClientMockEnv.ExistingPolicies, policyName), nil
}

func (c *S3AdminClientMocked) MakePolicy(ctx context.Context, policyName string, policy string) error {
	c.S3ClientMockSpy.MakePolicyCalled++
	if !c.CheckServerValid() {
		return fmt.Errorf("invalid server")
	}
	return nil
}

func (c *S3AdminClientMocked) UpdatePolicy(ctx context.Context, policyName string, policy string) error {
	c.S3ClientMockSpy.UpdatePolicyCalled++
	if !c.CheckServerValid() {
		return fmt.Errorf("invalid server")
	}
	if !slices.Contains(c.S3ClientMockEnv.ExistingPolicies, policyName) {
		return fmt.Errorf("policy does not exist")
	}
	return nil
}

func (c *S3AdminClientMocked) RemovePolicy(ctx context.Context, policyName string) error {
	c.S3ClientMockSpy.RemovePolicyCalled++
	if !c.CheckServerValid() {
		return fmt.Errorf("invalid server")
	}
	if !slices.Contains(c.S3ClientMockEnv.ExistingPolicies, policyName) {
		return fmt.Errorf("policy does not exist")
	}
	return nil
}

func (c *S3AdminClientMocked) ApplyPolicyToUser(ctx context.Context, policyName string, userName string) error {
	c.S3ClientMockSpy.ApplyPolicyToUserCalled++
	if !c.CheckServerValid() {
		return fmt.Errorf("invalid server")
	}
	if !slices.Contains(c.S3ClientMockEnv.ExistingPolicies, policyName) {
		return fmt.Errorf("policy does not exist")
	}
	return nil
}
