//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// e2eSem is unused; tests run serially against the shared RustFS instance.
var e2eSem chan struct{}

// Shared setup results, computed once in TestMain.
var (
	testRuntime       string
	testOperatorImage string
	testRunID         string
)

func TestMain(m *testing.M) {
	testRunID = fmt.Sprintf("%d", time.Now().Unix())

	ctx := context.Background()
	if err := globalSetup(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "e2e setup:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// globalSetup provisions the shared infrastructure once: kind cluster, image
// registry, RustFS and the s3ops operator. Per-test CRs are created and
// removed by the tests themselves.
func globalSetup(ctx context.Context) error {
	runtime, err := detectContainerRuntime(ctx)
	if err != nil {
		return err
	}
	testRuntime = runtime

	tag := *operatorImageTag
	if tag == "" {
		tag = fmt.Sprintf("e2e-%d", time.Now().Unix())
	}
	testOperatorImage = operatorImageBase + ":" + tag

	if err := ensureKindCluster(ctx); err != nil {
		return err
	}
	if err := ensureLocalRegistry(ctx, testRuntime); err != nil {
		return err
	}
	if err := deployRustFS(ctx); err != nil {
		return err
	}
	return deployOperator(ctx)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestS3ServerHappyPath covers the S3Server happy path: a server pointing at
// the shared RustFS instance becomes online with state SUCCESS.
func TestS3ServerHappyPath(t *testing.T) {
	ctx := context.Background()
	s := newTestState(t, "srv")

	must(t, s.iCreateARustFSServer(ctx))
	must(t, s.theServerShouldBecomeOnline(ctx))
}

// TestS3BucketHappyPath covers the S3Bucket happy path with a fixed bucket
// name: the bucket is created in RustFS and the connection secret is rendered.
func TestS3BucketHappyPath(t *testing.T) {
	ctx := context.Background()
	s := newTestState(t, "bkt")

	must(t, s.iCreateARustFSServer(ctx))
	must(t, s.iCreateABucketWithAFixedName(ctx))
	must(t, s.theBucketShouldBecomeReady(ctx))
	must(t, s.theBucketShouldExistInRustFS(ctx))
	must(t, s.theBucketSecretShouldExist(ctx))
}

// TestS3BucketNameGeneration covers the generated bucket name path: without
// disableNameGeneration the controller derives the name and stores it in
// status.name.
func TestS3BucketNameGeneration(t *testing.T) {
	ctx := context.Background()
	s := newTestState(t, "gen")

	must(t, s.iCreateARustFSServer(ctx))
	must(t, s.iCreateABucketWithAGeneratedName(ctx))
	must(t, s.theBucketShouldBecomeReady(ctx))
	must(t, s.theBucketShouldExistInRustFS(ctx))
}

// TestS3PolicyHappyPath covers the S3Policy happy path including an update of
// the policy content.
func TestS3PolicyHappyPath(t *testing.T) {
	ctx := context.Background()
	s := newTestState(t, "pol")

	must(t, s.iCreateARustFSServer(ctx))
	must(t, s.iCreateAPolicy(ctx))
	must(t, s.thePolicyShouldBecomeReady(ctx))
	must(t, s.iUpdateThePolicyContent(ctx))
	must(t, s.thePolicyShouldBecomeReady(ctx))
}

// TestS3UserHappyPath covers the S3User happy path: a user is created, its
// credentials secret is rendered and the credentials authenticate against
// RustFS.
func TestS3UserHappyPath(t *testing.T) {
	ctx := context.Background()
	s := newTestState(t, "usr")

	must(t, s.iCreateARustFSServer(ctx))
	must(t, s.iCreateAUser(ctx))
	must(t, s.theUserShouldBecomeReady(ctx))
	must(t, s.theUserCredentialsShouldAuthenticate(ctx))
}

// TestS3UserCredentialRotation covers the S3User rotation path against the
// shared RustFS instance: setting spec.rotationNonce rotates the secret key
// in place. The access key stays stable, the status records the nonce, and
// live checks prove the new credentials authenticate while the old ones are
// rejected.
func TestS3UserCredentialRotation(t *testing.T) {
	ctx := context.Background()
	s := newTestState(t, "rot")

	must(t, s.iCreateARustFSServer(ctx))
	must(t, s.iCreateAUser(ctx))
	must(t, s.theUserShouldBecomeReady(ctx))
	must(t, s.iRotateTheUserCredentials(ctx))
	must(t, s.theUserCredentialsShouldRotate(ctx))
}

// TestBucketUserTemplateChain covers the bucket createUserFromTemplate
// happy path: the operator auto-creates policy and user objects and the
// generated user can write to and read from the new bucket.
func TestBucketUserTemplateChain(t *testing.T) {
	ctx := context.Background()
	s := newTestState(t, "chn")

	must(t, s.iCreateARustFSServer(ctx))
	must(t, s.iCreateABucketWithUserTemplate(ctx))
	must(t, s.theBucketShouldBecomeReady(ctx))
	must(t, s.theTemplatedPolicyAndUserShouldBecomeReady(ctx))
	must(t, s.theGeneratedUserShouldWriteAndRead(ctx))
}
