package s3client

import (
	"context"
	"fmt"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/odit-services/s3ops/api/v1alpha1"
)

const (
	ServerTypeMinio  = "minio"
	ServerTypeIonos  = "ionos"
	ServerTypeRustfs = "rustfs"
)

const LogLevelInfo = "INFO"

type S3ClientFactory interface {
	NewClient(s3Server v1alpha1.S3Server) (S3Client, error)
	NewAdminClient(s3Server v1alpha1.S3Server) (S3AdminClient, error)
}
type S3ClientFactoryDefault struct{}

func (f *S3ClientFactoryDefault) NewClient(s3Server v1alpha1.S3Server) (S3Client, error) {
	switch s3Server.Spec.Type {
	case ServerTypeMinio:
		return minio.New(s3Server.Spec.Endpoint, &minio.Options{
			Creds:  credentials.NewStaticV4(s3Server.Spec.Auth.AccessKey, s3Server.Spec.Auth.SecretKey, ""),
			Secure: s3Server.Spec.TLS,
		})
	case ServerTypeIonos:
		return NewIonosClient(s3Server.Spec.Endpoint, s3Server.Spec.Auth.AccessKey, s3Server.Spec.Auth.SecretKey, s3Server.Spec.TLS)
	case ServerTypeRustfs:
		return minio.New(s3Server.Spec.Endpoint, &minio.Options{
			Creds:  credentials.NewStaticV4(s3Server.Spec.Auth.AccessKey, s3Server.Spec.Auth.SecretKey, ""),
			Secure: s3Server.Spec.TLS,
		})
	default:
		return nil, fmt.Errorf("not implemented")
	}
}

func (f *S3ClientFactoryDefault) NewAdminClient(s3Server v1alpha1.S3Server) (S3AdminClient, error) {
	switch s3Server.Spec.Type {
	case ServerTypeMinio:
		return NewMinioAdminClient(s3Server.Spec.Endpoint, s3Server.Spec.Auth.AccessKey, s3Server.Spec.Auth.SecretKey, s3Server.Spec.TLS)
	case ServerTypeIonos:
		return NewIonosAdminClient(s3Server.Spec.Endpoint, s3Server.Spec.Auth.AccessKey, s3Server.Spec.Auth.SecretKey, s3Server.Spec.Auth.ApiToken, s3Server.Spec.TLS, s3Server.Spec.ProviderOptions)
	case ServerTypeRustfs:
		return NewRustfsAdminClient(s3Server.Spec.Endpoint, s3Server.Spec.Auth.AccessKey, s3Server.Spec.Auth.SecretKey, s3Server.Spec.TLS, s3Server.Spec.ProviderOptions)
	default:
		return nil, fmt.Errorf("not implemented")
	}
}

type S3Client interface {
	HealthCheck(time.Duration) (context.CancelFunc, error)
	IsOnline() bool
	BucketExists(context.Context, string) (bool, error)
	MakeBucket(context.Context, string, minio.MakeBucketOptions) error
	RemoveBucket(context.Context, string) error
}

type S3AdminClient interface {
	UserExists(context.Context, string) (bool, error)
	MakeUser(context.Context, string) (string, string, string, error)
	RemoveUser(context.Context, string) error
	// RotateCredentials rotates the secret key for an existing user.
	// identifier is the provider-side user identifier (for MinIO/RustFS this
	// equals the access key, for IONOS it is the IAM user ID).
	// currentAccessKey is the access key currently stored in the user secret
	// (for IONOS this is the S3 key ID that will be replaced).
	// It returns the new access key and secret key. The identifier itself is
	// stable across rotation for all backends.
	RotateCredentials(ctx context.Context, identifier string, currentAccessKey string) (newAccessKey string, newSecretKey string, err error)
	PolicyExists(context.Context, string) (bool, error)
	MakePolicy(context.Context, string, string) error
	UpdatePolicy(context.Context, string, string) error
	RemovePolicy(context.Context, string) error
	ApplyPolicyToUser(context.Context, string, string) error
	GetType() string
}
