//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"
)

// suiteState carries the resources of a single test. Cleanup deletes the CRs
// in reverse dependency order; buckets are emptied first because the
// controller cannot remove non-empty buckets.
type suiteState struct {
	t         *testing.T
	tag       string
	server    string
	buckets   []string
	policies  []string
	users     []string
	bucketCRs []namespacedName
	policyCRs []namespacedName
	userCRs   []namespacedName
	// rotationNonce is the nonce used by iRotateTheUserCredentials;
	// oldAccessKey/oldSecretKey hold the pre-rotation credentials.
	rotationNonce string
	oldAccessKey  string
	oldSecretKey  string
}

type namespacedName struct {
	name      string
	namespace string
}

func newTestState(t *testing.T, tag string) *suiteState {
	t.Helper()
	s := &suiteState{t: t, tag: tag}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		s.cleanupTestResources(ctx)
	})
	return s
}

// resourceName returns a DNS-1123 and S3 compatible name unique to this run.
func (s *suiteState) resourceName(base string) string {
	return fmt.Sprintf("e2e-%s-%s-%s", base, s.tag, testRunID)
}

func (s *suiteState) cleanupTestResources(ctx context.Context) {
	// Reverse dependency order: buckets (empty S3 buckets first so the
	// finalizer can remove them), then users, policies, server.
	for _, b := range s.buckets {
		_ = emptyBucket(ctx, b)
	}
	for _, nn := range s.bucketCRs {
		_, _ = command(ctx, "kubectl", "-n", nn.namespace, "delete", "s3bucket", nn.name, "--ignore-not-found", "--timeout=120s")
	}
	for _, nn := range s.bucketCRs {
		_ = waitForDeletion(ctx, "s3bucket", nn.namespace, nn.name)
	}
	for _, nn := range s.userCRs {
		_, _ = command(ctx, "kubectl", "-n", nn.namespace, "delete", "s3user", nn.name, "--ignore-not-found", "--timeout=120s")
	}
	for _, nn := range s.policyCRs {
		_, _ = command(ctx, "kubectl", "-n", nn.namespace, "delete", "s3policy", nn.name, "--ignore-not-found", "--timeout=120s")
	}
	if s.server != "" {
		_, _ = command(ctx, "kubectl", "-n", e2eNamespace, "delete", "s3server", s.server, "--ignore-not-found", "--timeout=120s")
	}
}

func (s *suiteState) trackBucketCR(name string) {
	s.bucketCRs = append(s.bucketCRs, namespacedName{name: name, namespace: e2eNamespace})
}

func (s *suiteState) trackBucket(bucket string) {
	for _, existing := range s.buckets {
		if existing == bucket {
			return
		}
	}
	s.buckets = append(s.buckets, bucket)
}

func (s *suiteState) trackPolicyCR(name string) {
	s.policyCRs = append(s.policyCRs, namespacedName{name: name, namespace: e2eNamespace})
}

func (s *suiteState) trackUserCR(name string) {
	s.userCRs = append(s.userCRs, namespacedName{name: name, namespace: e2eNamespace})
}

// --- S3Server steps ---

func (s *suiteState) iCreateARustFSServer(ctx context.Context) error {
	name := s.resourceName("srv")
	manifest := fmt.Sprintf(`
apiVersion: s3.odit.services/v1alpha1
kind: S3Server
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  type: rustfs
  tls: false
  endpoint: rustfs.%[2]s.svc.cluster.local:9000
  auth:
    accessKey: %[3]s
    secretKey: %[4]s
`, name, e2eNamespace, rustFSAccessKey, rustFSSecretKey)
	if _, err := kubectlApply(ctx, manifest); err != nil {
		return fmt.Errorf("apply s3server: %w", err)
	}
	s.server = name
	return nil
}

func (s *suiteState) theServerShouldBecomeOnline(ctx context.Context) error {
	if s.server == "" {
		return fmt.Errorf("no server was created")
	}
	if err := waitForCRField(ctx, "s3server", e2eNamespace, s.server, ".status.online", "true", 3*time.Minute); err != nil {
		return fmt.Errorf("server online: %w", err)
	}
	return waitForCRField(ctx, "s3server", e2eNamespace, s.server, ".status.state", "SUCCESS", 3*time.Minute)
}

// --- S3Bucket steps ---

func (s *suiteState) iCreateABucketWithAFixedName(ctx context.Context) error {
	name := s.resourceName("bkt")
	if err := s.applyBucket(ctx, name, true, ""); err != nil {
		return err
	}
	s.trackBucket(name)
	return nil
}

func (s *suiteState) iCreateABucketWithAGeneratedName(ctx context.Context) error {
	name := s.resourceName("gen")
	return s.applyBucket(ctx, name, false, "")
}

func (s *suiteState) iCreateABucketWithUserTemplate(ctx context.Context) error {
	name := s.resourceName("tpl")
	if err := s.applyBucket(ctx, name, true, "readwrite"); err != nil {
		return err
	}
	s.trackBucket(name)
	return nil
}

func (s *suiteState) applyBucket(ctx context.Context, name string, fixedName bool, template string) error {
	disableNames := "false"
	if fixedName {
		disableNames = "true"
	}
	templateLine := ""
	if template != "" {
		templateLine = fmt.Sprintf("  createUserFromTemplate: %s", template)
	}
	manifest := fmt.Sprintf(`
apiVersion: s3.odit.services/v1alpha1
kind: S3Bucket
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  serverRef:
    name: %[3]s
    namespace: %[2]s
  region: us-east-1
  objectLocking: false
  disableNameGeneration: %[4]s
%[5]s
`, name, e2eNamespace, s.server, disableNames, templateLine)
	if _, err := kubectlApply(ctx, manifest); err != nil {
		return fmt.Errorf("apply s3bucket: %w", err)
	}
	s.trackBucketCR(name)
	return nil
}

// bucketName resolves the effective S3 bucket name from the CR status.
func (s *suiteState) bucketName(ctx context.Context, crName string) (string, error) {
	return getCRField(ctx, "s3bucket", e2eNamespace, crName, ".status.name")
}

func (s *suiteState) theBucketShouldBecomeReady(ctx context.Context) error {
	if len(s.bucketCRs) == 0 {
		return fmt.Errorf("no bucket was created")
	}
	name := s.bucketCRs[len(s.bucketCRs)-1].name
	if err := waitForCRField(ctx, "s3bucket", e2eNamespace, name, ".status.state", "SUCCESS", 5*time.Minute); err != nil {
		return fmt.Errorf("bucket state: %w", err)
	}
	if err := waitForCRField(ctx, "s3bucket", e2eNamespace, name, ".status.created", "true", 5*time.Minute); err != nil {
		return fmt.Errorf("bucket created: %w", err)
	}
	bucket, err := s.bucketName(ctx, name)
	if err != nil {
		return fmt.Errorf("bucket status.name: %w", err)
	}
	if bucket == "" {
		return fmt.Errorf("bucket status.name is empty")
	}
	s.trackBucket(bucket)
	return nil
}

func (s *suiteState) theBucketShouldExistInRustFS(ctx context.Context) error {
	name := s.bucketCRs[len(s.bucketCRs)-1].name
	bucket, err := s.bucketName(ctx, name)
	if err != nil {
		return err
	}
	return waitFor(ctx, 3*time.Minute, func(ctx context.Context) error {
		return headBucket(ctx, bucket)
	})
}

func (s *suiteState) theBucketSecretShouldExist(ctx context.Context) error {
	name := s.bucketCRs[len(s.bucketCRs)-1].name
	bucket, err := s.bucketName(ctx, name)
	if err != nil {
		return err
	}
	secretName := name + "-bkt"
	got, err := getSecretValue(ctx, e2eNamespace, secretName, "bucketname")
	if err != nil {
		return fmt.Errorf("bucket secret: %w", err)
	}
	if got != bucket {
		return fmt.Errorf("bucket secret bucketname = %q, want %q", got, bucket)
	}
	return nil
}

// --- S3Policy steps ---

func (s *suiteState) policyContent(bucket string) string {
	return fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject","s3:PutObject","s3:ListBucket"],"Resource":["arn:aws:s3:::%[1]s","arn:aws:s3:::%[1]s/*"]}]}`, bucket)
}

func (s *suiteState) iCreateAPolicy(ctx context.Context) error {
	name := s.resourceName("pol")
	manifest := fmt.Sprintf(`
apiVersion: s3.odit.services/v1alpha1
kind: S3Policy
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  serverRef:
    name: %[3]s
    namespace: %[2]s
  policyContent: '%[4]s'
`, name, e2eNamespace, s.server, s.policyContent("e2e-placeholder"))
	if _, err := kubectlApply(ctx, manifest); err != nil {
		return fmt.Errorf("apply s3policy: %w", err)
	}
	s.trackPolicyCR(name)
	return nil
}

func (s *suiteState) thePolicyShouldBecomeReady(ctx context.Context) error {
	if len(s.policyCRs) == 0 {
		return fmt.Errorf("no policy was created")
	}
	name := s.policyCRs[len(s.policyCRs)-1].name
	if err := waitForCRField(ctx, "s3policy", e2eNamespace, name, ".status.state", "SUCCESS", 3*time.Minute); err != nil {
		return fmt.Errorf("policy state: %w", err)
	}
	got, err := getCRField(ctx, "s3policy", e2eNamespace, name, ".status.name")
	if err != nil {
		return fmt.Errorf("policy status.name: %w", err)
	}
	if got == "" {
		return fmt.Errorf("policy status.name is empty")
	}
	return nil
}

func (s *suiteState) iUpdateThePolicyContent(ctx context.Context) error {
	name := s.policyCRs[len(s.policyCRs)-1].name
	// Fetch the resource version to avoid update conflicts, then patch the content.
	get, err := command(ctx, "kubectl", "-n", e2eNamespace, "get", "s3policy", name, "-o", "jsonpath={.spec.policyContent}")
	if err != nil {
		return fmt.Errorf("get policy content: %w", err)
	}
	updated := strings.Replace(get, "s3:ListBucket", "s3:ListBucket", 1)
	if !strings.Contains(updated, "s3:GetBucketLocation") {
		updated = strings.Replace(updated, `"s3:ListBucket"`, `"s3:ListBucket", "s3:GetBucketLocation"`, 1)
	}
	// Escape single quotes for the --patch JSON payload.
	patch := fmt.Sprintf(`{"spec":{"policyContent":%s}}`, jsonString(updated))
	if _, err := command(ctx, "kubectl", "-n", e2eNamespace, "patch", "s3policy", name, "--type=merge", "-p", patch); err != nil {
		return fmt.Errorf("patch policy: %w", err)
	}
	return nil
}

// --- S3User steps ---

func (s *suiteState) iCreateAUser(ctx context.Context) error {
	name := s.resourceName("usr")
	manifest := fmt.Sprintf(`
apiVersion: s3.odit.services/v1alpha1
kind: S3User
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  serverRef:
    name: %[3]s
    namespace: %[2]s
`, name, e2eNamespace, s.server)
	if _, err := kubectlApply(ctx, manifest); err != nil {
		return fmt.Errorf("apply s3user: %w", err)
	}
	s.trackUserCR(name)
	return nil
}

func (s *suiteState) theUserShouldBecomeReady(ctx context.Context) error {
	if len(s.userCRs) == 0 {
		return fmt.Errorf("no user was created")
	}
	name := s.userCRs[len(s.userCRs)-1].name
	if err := waitForCRField(ctx, "s3user", e2eNamespace, name, ".status.state", "SUCCESS", 3*time.Minute); err != nil {
		return fmt.Errorf("user state: %w", err)
	}
	secretRef, err := getCRField(ctx, "s3user", e2eNamespace, name, ".status.secretRef")
	if err != nil {
		return fmt.Errorf("user secretRef: %w", err)
	}
	if secretRef == "" {
		return fmt.Errorf("user status.secretRef is empty")
	}
	accessKey, err := getSecretValue(ctx, e2eNamespace, secretRef, "accessKey")
	if err != nil || accessKey == "" {
		return fmt.Errorf("user secret accessKey missing: %w", err)
	}
	return nil
}

func (s *suiteState) theUserCredentialsShouldAuthenticate(ctx context.Context) error {
	name := s.userCRs[len(s.userCRs)-1].name
	accessKey, secretKey, err := s.userCredentials(ctx, name)
	if err != nil {
		return err
	}
	return waitFor(ctx, 3*time.Minute, func(ctx context.Context) error {
		out, err := runInAWSPodWithCredsOutput(ctx, accessKey, secretKey, "aws", "--endpoint-url", "http://rustfs:9000", "s3api", "list-buckets")
		if err == nil {
			return nil
		}
		// A fresh user without policies may be denied ListBuckets, but its
		// credentials must be recognized. Only auth failures fail the test.
		if isAuthFailure(out + err.Error()) {
			return fmt.Errorf("user credentials rejected: %w\n%s", err, out)
		}
		return nil
	})
}

func (s *suiteState) userCredentials(ctx context.Context, userCRName string) (string, string, error) {
	secretRef, err := getCRField(ctx, "s3user", e2eNamespace, userCRName, ".status.secretRef")
	if err != nil {
		return "", "", err
	}
	accessKey, err := getSecretValue(ctx, e2eNamespace, secretRef, "accessKey")
	if err != nil {
		return "", "", err
	}
	secretKey, err := getSecretValue(ctx, e2eNamespace, secretRef, "secretKey")
	if err != nil {
		return "", "", err
	}
	return accessKey, secretKey, nil
}

// iRotateTheUserCredentials records the current credentials and triggers a
// rotation by patching a unique rotationNonce onto the S3User.
func (s *suiteState) iRotateTheUserCredentials(ctx context.Context) error {
	if len(s.userCRs) == 0 {
		return fmt.Errorf("no user was created")
	}
	name := s.userCRs[len(s.userCRs)-1].name
	oldAccessKey, oldSecretKey, err := s.userCredentials(ctx, name)
	if err != nil {
		return fmt.Errorf("pre-rotation credentials: %w", err)
	}
	if oldAccessKey == "" || oldSecretKey == "" {
		return fmt.Errorf("pre-rotation credentials are empty")
	}
	s.oldAccessKey = oldAccessKey
	s.oldSecretKey = oldSecretKey
	s.rotationNonce = fmt.Sprintf("e2e-rotate-%s", testRunID)

	patch := fmt.Sprintf(`{"spec":{"rotationNonce":%s}}`, jsonString(s.rotationNonce))
	if _, err := command(ctx, "kubectl", "-n", e2eNamespace, "patch", "s3user", name, "--type=merge", "-p", patch); err != nil {
		return fmt.Errorf("patch rotationNonce: %w", err)
	}
	return nil
}

// theUserCredentialsShouldRotate waits for the rotation to be observed in the
// status, verifies the secret key changed in place (access key stable on
// RustFS), and checks live behavior: the new credentials authenticate while
// the old ones are rejected with an auth error.
func (s *suiteState) theUserCredentialsShouldRotate(ctx context.Context) error {
	if s.rotationNonce == "" {
		return fmt.Errorf("no rotation was triggered")
	}
	name := s.userCRs[len(s.userCRs)-1].name
	if err := waitForCRField(ctx, "s3user", e2eNamespace, name, ".status.observedRotationNonce", s.rotationNonce, 5*time.Minute); err != nil {
		return fmt.Errorf("observed rotation nonce: %w", err)
	}
	if err := waitForCRField(ctx, "s3user", e2eNamespace, name, ".status.lastAction", "ROTATE", 5*time.Minute); err != nil {
		return fmt.Errorf("rotation last action: %w", err)
	}
	lastRotated, err := getCRField(ctx, "s3user", e2eNamespace, name, ".status.lastRotatedAt")
	if err != nil {
		return fmt.Errorf("rotation timestamp: %w", err)
	}
	if lastRotated == "" {
		return fmt.Errorf("status.lastRotatedAt is empty")
	}

	newAccessKey, newSecretKey, err := s.userCredentials(ctx, name)
	if err != nil {
		return fmt.Errorf("post-rotation credentials: %w", err)
	}
	if newAccessKey != s.oldAccessKey {
		return fmt.Errorf("access key changed during RustFS rotation: %q -> %q, want stable", s.oldAccessKey, newAccessKey)
	}
	if newSecretKey == "" {
		return fmt.Errorf("rotated secret key is empty")
	}
	if newSecretKey == s.oldSecretKey {
		return fmt.Errorf("secret key did not change during rotation")
	}

	return waitFor(ctx, 3*time.Minute, func(ctx context.Context) error {
		// The new credentials must be recognized (a policy-less user may
		// still be denied ListBuckets, but must not fail authentication).
		outNew, errNew := runInAWSPodWithCredsOutput(ctx, newAccessKey, newSecretKey,
			"aws", "--endpoint-url", "http://rustfs:9000", "s3api", "list-buckets")
		if errNew != nil && isAuthFailure(outNew+errNew.Error()) {
			return fmt.Errorf("rotated credentials rejected: %w\n%s", errNew, outNew)
		}
		// The old credentials must be rejected with an auth error.
		outOld, errOld := runInAWSPodWithCredsOutput(ctx, s.oldAccessKey, s.oldSecretKey,
			"aws", "--endpoint-url", "http://rustfs:9000", "s3api", "list-buckets")
		if errOld == nil {
			return fmt.Errorf("old credentials still accepted after rotation")
		}
		if !isAuthFailure(outOld + errOld.Error()) {
			return fmt.Errorf("old credentials not yet rejected with an auth error, retrying: %w", errOld)
		}
		return nil
	})
}

// --- template chain steps ---

func (s *suiteState) theTemplatedPolicyAndUserShouldBecomeReady(ctx context.Context) error {
	if len(s.bucketCRs) == 0 {
		return fmt.Errorf("no bucket was created")
	}
	name := s.bucketCRs[len(s.bucketCRs)-1].name
	s.trackPolicyCR(name)
	s.trackUserCR(name)
	if err := waitForCRField(ctx, "s3policy", e2eNamespace, name, ".status.state", "SUCCESS", 5*time.Minute); err != nil {
		return fmt.Errorf("templated policy state: %w", err)
	}
	if err := waitForCRField(ctx, "s3user", e2eNamespace, name, ".status.state", "SUCCESS", 5*time.Minute); err != nil {
		return fmt.Errorf("templated user state: %w", err)
	}
	return nil
}

func (s *suiteState) theGeneratedUserShouldWriteAndRead(ctx context.Context) error {
	bucketCR := s.bucketCRs[len(s.bucketCRs)-1].name
	bucket, err := s.bucketName(ctx, bucketCR)
	if err != nil {
		return err
	}
	accessKey, secretKey, err := s.userCredentials(ctx, bucketCR)
	if err != nil {
		return fmt.Errorf("templated user credentials: %w", err)
	}
	want := fmt.Sprintf("hello-from-%s", s.tag)
	key := "e2e-chain-test-object"

	if err := waitFor(ctx, 5*time.Minute, func(ctx context.Context) error {
		_, err := runInAWSPodWithCredsInput(ctx, want, accessKey, secretKey,
			"aws", "--endpoint-url", "http://rustfs:9000", "s3", "cp", "-", fmt.Sprintf("s3://%s/%s", bucket, key))
		return err
	}); err != nil {
		return fmt.Errorf("put object as generated user: %w", err)
	}

	got, err := runInAWSPodWithCredsOutput(ctx, accessKey, secretKey,
		"aws", "--endpoint-url", "http://rustfs:9000", "s3", "cp", fmt.Sprintf("s3://%s/%s", bucket, key), "-")
	if err != nil {
		return fmt.Errorf("get object as generated user: %w", err)
	}
	if !strings.Contains(got, want) {
		return fmt.Errorf("roundtrip mismatch: got %q, want it to contain %q", got, want)
	}
	return nil
}

// --- generic k8s/S3 helpers ---

func waitForCRField(ctx context.Context, kind, namespace, name, jsonpath, want string, timeout time.Duration) error {
	return waitFor(ctx, timeout, func(ctx context.Context) error {
		got, err := getCRField(ctx, kind, namespace, name, jsonpath)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("%s/%s %s = %q, want %q", kind, name, jsonpath, got, want)
		}
		return nil
	})
}

func getCRField(ctx context.Context, kind, namespace, name, jsonpath string) (string, error) {
	out, err := command(ctx, "kubectl", "-n", namespace, "get", kind, name, "-o", "jsonpath={"+jsonpath+"}")
	if err != nil {
		return "", fmt.Errorf("get %s/%s %s: %w", kind, name, jsonpath, err)
	}
	return strings.TrimSpace(out), nil
}

func waitForDeletion(ctx context.Context, kind, namespace, name string) error {
	return waitFor(ctx, 3*time.Minute, func(ctx context.Context) error {
		_, err := command(ctx, "kubectl", "-n", namespace, "get", kind, name)
		if err == nil {
			return fmt.Errorf("%s/%s still exists", kind, name)
		}
		if strings.Contains(err.Error(), "not found") {
			return nil
		}
		return err
	})
}

func getSecretValue(ctx context.Context, namespace, secretName, key string) (string, error) {
	out, err := command(ctx, "kubectl", "-n", namespace, "get", "secret", secretName, "-o", "jsonpath={.data."+key+"}")
	if err != nil {
		return "", err
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil {
		return "", fmt.Errorf("decode secret %s/%s key %s: %w", namespace, secretName, key, err)
	}
	return string(decoded), nil
}

func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func headBucket(ctx context.Context, bucket string) error {
	return runInAWSPod(ctx,
		"aws", "--endpoint-url", "http://rustfs:9000", "s3api", "head-bucket", "--bucket", bucket)
}

func emptyBucket(ctx context.Context, bucket string) error {
	return runInAWSPod(ctx,
		"aws", "--endpoint-url", "http://rustfs:9000", "s3", "rm", "s3://"+bucket, "--recursive")
}

func isAuthFailure(output string) bool {
	for _, marker := range []string{"InvalidAccessKeyId", "InvalidClientTokenId", "SignatureDoesNotMatch", "NoSuchAccessKey", "UnrecognizedClientException"} {
		if strings.Contains(output, marker) {
			return true
		}
	}
	return false
}

func runInAWSPod(ctx context.Context, args ...string) error {
	_, err := runInAWSPodWithCredsOutput(ctx, rustFSAccessKey, rustFSSecretKey, args...)
	return err
}

func runInAWSPodWithCredsOutput(ctx context.Context, accessKey, secretKey string, args ...string) (string, error) {
	return runInAWSPodWithCredsInput(ctx, "", accessKey, secretKey, args...)
}

func runInAWSPodWithCredsInput(ctx context.Context, stdin, accessKey, secretKey string, args ...string) (string, error) {
	podName := fmt.Sprintf("aws-cli-%d", time.Now().UnixNano())
	runArgs := []string{
		"-n", e2eNamespace, "run", podName, "--rm", "-i", "--restart=Never",
		"--image", "docker.io/amazon/aws-cli:2.17.50",
		"--env", "AWS_ACCESS_KEY_ID=" + accessKey,
		"--env", "AWS_SECRET_ACCESS_KEY=" + secretKey,
		"--env", "AWS_DEFAULT_REGION=us-east-1",
		"--command", "--",
	}
	runArgs = append(runArgs, args...)
	cmd, out, err := kubectlRun(ctx, stdin, runArgs...)
	if err != nil {
		return out, fmt.Errorf("%s failed: %w\noutput: %s", strings.Join(cmd, " "), err, out)
	}
	return out, nil
}
