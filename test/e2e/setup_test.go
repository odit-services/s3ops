//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	clusterName       = "s3ops-e2e"
	registryName      = "kind-registry"
	registryPort      = "5001"
	kindNodeImage     = "docker.io/kindest/node:v1.32.5"
	operatorImageBase = "localhost:5001/s3ops"
	e2eNamespace      = "s3ops-e2e"
	operatorNamespace = "s3ops-system"
	rustFSAccessKey   = "rustfsadmin"
	rustFSSecretKey   = "rustfsadmin"
)

var containerRuntimeFlag = flag.String("container-runtime", envDefault("CONTAINER_RUNTIME", "auto"), "container runtime for image builds: auto, docker, or podman")
var operatorImageTag = flag.String("operator-image-tag", envDefault("OPERATOR_IMAGE_TAG", ""), "unique tag for the e2e operator image; auto-generated if empty")

func detectContainerRuntime(ctx context.Context) (string, error) {
	configured := strings.TrimSpace(*containerRuntimeFlag)
	if configured != "" && configured != "auto" {
		if _, err := exec.LookPath(configured); err != nil {
			return "", fmt.Errorf("container runtime %q not found: %w", configured, err)
		}
		return configured, nil
	}

	for _, candidate := range []string{"docker", "podman"} {
		if _, err := exec.LookPath(candidate); err != nil {
			continue
		}
		if _, err := command(ctx, candidate, "info"); err == nil {
			return candidate, nil
		}
	}
	return "", errors.New("neither docker nor podman is available for image builds")
}

func ensureKindCluster(ctx context.Context) error {
	if _, err := command(ctx, "kind", "get", "clusters"); err != nil {
		return fmt.Errorf("kind CLI is required: %w", err)
	}
	clusters, err := command(ctx, "kind", "get", "clusters")
	if err != nil {
		return err
	}
	if !containsLine(clusters, clusterName) {
		configPath, cleanup, err := kindConfigWithRegistry()
		if err != nil {
			return err
		}
		defer cleanup()
		if _, err := command(ctx, "kind", "create", "cluster", "--name", clusterName, "--config", configPath, "--wait", "120s"); err != nil {
			return err
		}
	}

	if _, err := command(ctx, "kubectl", "cluster-info", "--context", "kind-"+clusterName); err != nil {
		return err
	}
	return nil
}

func kindConfigWithRegistry() (string, func(), error) {
	file, err := os.CreateTemp("", "s3ops-e2e-kind-*.yaml")
	if err != nil {
		return "", func() {}, err
	}
	content := fmt.Sprintf(`kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    image: %[3]s
containerdConfigPatches:
  - |-
    [plugins."io.containerd.grpc.v1.cri".registry.mirrors."localhost:%[1]s"]
      endpoint = ["http://%[2]s:5000"]
`, registryPort, registryName, kindNodeImage)
	if _, err := file.WriteString(content); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return "", func() {}, err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(file.Name())
		return "", func() {}, err
	}
	return file.Name(), func() { _ = os.Remove(file.Name()) }, nil
}

func ensureLocalRegistry(ctx context.Context, containerRuntime string) error {
	// Reuse a running registry (it may serve other kind clusters on this host).
	if out, err := command(ctx, containerRuntime, "ps", "--filter", "name=^"+registryName+"$", "--format", "{{.Names}}"); err == nil && containsLine(out, registryName) {
		return nil
	}
	_, _ = command(ctx, containerRuntime, "rm", "-f", registryName)

	_, err := command(ctx, containerRuntime,
		"run", "-d", "--restart=always",
		"--network", "kind",
		"-p", "127.0.0.1:"+registryPort+":5000",
		"--name", registryName,
		"docker.io/library/registry:2",
	)
	return err
}

func deployRustFS(ctx context.Context) error {
	if _, err := kubectlApply(ctx, rustFSManifest()); err != nil {
		return err
	}
	return waitFor(ctx, 3*time.Minute, func(ctx context.Context) error {
		_, err := command(ctx, "kubectl", "-n", e2eNamespace, "rollout", "status", "deployment/rustfs", "--timeout=10s")
		return err
	})
}

func rustFSManifest() string {
	return fmt.Sprintf(`
apiVersion: v1
kind: Namespace
metadata:
  name: %[1]s
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: rustfs
  namespace: %[1]s
spec:
  replicas: 1
  selector:
    matchLabels:
      app: rustfs
  template:
    metadata:
      labels:
        app: rustfs
    spec:
      securityContext:
        fsGroup: 10001
      containers:
        - name: rustfs
          image: docker.io/rustfs/rustfs:latest
          ports:
            - containerPort: 9000
            - containerPort: 9001
          env:
            - name: RUSTFS_ACCESS_KEY
              value: %[2]s
            - name: RUSTFS_SECRET_KEY
              value: %[3]s
          volumeMounts:
            - name: data
              mountPath: /data
            - name: logs
              mountPath: /logs
      volumes:
        - name: data
          emptyDir: {}
        - name: logs
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: rustfs
  namespace: %[1]s
spec:
  selector:
    app: rustfs
  ports:
    - name: s3
      port: 9000
      targetPort: 9000
    - name: console
      port: 9001
      targetPort: 9001
`, e2eNamespace, rustFSAccessKey, rustFSSecretKey)
}

func deployOperator(ctx context.Context) error {
	// CRDs first so the operator starts against a prepared API.
	if _, err := command(ctx, "make", "install"); err != nil {
		return fmt.Errorf("make install: %w", err)
	}

	if _, err := command(ctx, testRuntime, "build", "-t", testOperatorImage, "."); err != nil {
		return fmt.Errorf("operator image build: %w", err)
	}
	// --tls-verify is podman only; docker already pushes over plain HTTP to a localhost registry.
	pushArgs := []string{"push", testOperatorImage}
	if filepath.Base(testRuntime) == "podman" {
		pushArgs = []string{"push", "--tls-verify=false", testOperatorImage}
	}
	if _, err := command(ctx, testRuntime, pushArgs...); err != nil {
		return fmt.Errorf("operator image push: %w", err)
	}

	manifest, err := operatorManifest()
	if err != nil {
		return err
	}
	if _, err := kubectlApply(ctx, manifest); err != nil {
		return err
	}
	return waitFor(ctx, 5*time.Minute, func(ctx context.Context) error {
		_, err := command(ctx, "kubectl", "-n", operatorNamespace, "rollout", "status", "deployment/s3ops-controller-manager", "--timeout=10s")
		return err
	})
}

// operatorManifest renders config/default with kustomize and swaps the manager
// image for the freshly built e2e image without touching the working tree.
func operatorManifest() (string, error) {
	kustomize, err := ensureKustomize()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(kustomize, "build", "config/default")
	cmd.Dir = repoRoot()
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("kustomize build failed: %w\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}

	var rendered []string
	replaced := false
	for _, line := range strings.Split(stdout.String(), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "image:") && strings.Contains(trimmed, "s3ops") {
			indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
			line = indent + "image: " + testOperatorImage
			replaced = true
		}
		rendered = append(rendered, line)
	}
	if !replaced {
		return "", errors.New("operator manifest does not contain an s3ops manager image to replace")
	}
	return strings.Join(rendered, "\n"), nil
}

func ensureKustomize() (string, error) {
	matches, err := filepath.Glob(filepath.Join(repoRoot(), "bin", "kustomize-*"))
	if err == nil && len(matches) > 0 {
		return matches[0], nil
	}
	if path, err := exec.LookPath("kustomize"); err == nil {
		return path, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := command(ctx, "make", "kustomize"); err != nil {
		return "", fmt.Errorf("make kustomize: %w", err)
	}
	matches, err = filepath.Glob(filepath.Join(repoRoot(), "bin", "kustomize-*"))
	if err != nil || len(matches) == 0 {
		return "", errors.New("kustomize binary not found after make kustomize")
	}
	return matches[0], nil
}

func waitFor(ctx context.Context, timeout time.Duration, fn func(context.Context) error) error {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		last = fn(ctx)
		if last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return fmt.Errorf("timed out after %s: %w", timeout, last)
}

func command(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = os.Environ()
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Dir = repoRoot()
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%s %s failed: %w\nstdout: %s\nstderr: %s", name, strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return stdout.String(), nil
}

func kubectlApply(ctx context.Context, manifest string) (string, error) {
	cmd := exec.CommandContext(ctx, "kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(manifest)
	cmd.Dir = repoRoot()
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("kubectl apply failed: %w\nstdout: %s\nstderr: %s\nmanifest:\n%s", err, stdout.String(), stderr.String(), manifest)
	}
	return stdout.String(), nil
}

// kubectlRun executes kubectl with an optional stdin payload and returns the
// invoked command, its combined output and the run error.
func kubectlRun(ctx context.Context, stdin string, args ...string) ([]string, string, error) {
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	cmd.Dir = repoRoot()
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	combined := stdout.String() + stderr.String()
	return append([]string{"kubectl"}, args...), combined, err
}

func containsLine(output, line string) bool {
	for _, candidate := range strings.Split(output, "\n") {
		if strings.TrimSpace(candidate) == line {
			return true
		}
	}
	return false
}

func envDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func repoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "."
		}
		dir = parent
	}
}
