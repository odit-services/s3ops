/*
Copyright 2024.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	gonanoid "github.com/matoous/go-nanoid/v2"
	"github.com/minio/minio-go/v7"
	s3oditservicesv1alpha1 "github.com/odit-services/s3ops/api/v1alpha1"
	s3client "github.com/odit-services/s3ops/internal/services/s3client"
)

// Keys used in the connection secrets managed by the controllers.
const (
	secretDataKeyBucketName  = "bucketname"
	secretDataKeyEndpoint    = "endpoint"
	secretDataKeyEndpointURL = "endpoint_url"
	secretDataKeyRegion      = "region"
	secretDataKeyTLS         = "tls"
	secretDataKeyAccessKey   = "accessKey"
	secretDataKeySecretKey   = "secretKey"
	secretDataKeyIdentifier  = "identifier"
	// Rotation bookkeeping keys in the user secret. Pending credentials are
	// persisted before the backend switch so a retry resumes instead of
	// provisioning again; applied credentials record the completed switch so
	// a retry repairs only the status. Consumers must keep reading
	// accessKey/secretKey/identifier.
	secretDataKeyPendingAccessKey     = "pendingAccessKey"
	secretDataKeyPendingSecretKey     = "pendingSecretKey"
	secretDataKeyPendingRotationNonce = "pendingRotationNonce"
	secretDataKeyPendingOldAccessKey  = "pendingOldAccessKey"
	secretDataKeyAppliedRotationNonce = "appliedRotationNonce"
	secretDataKeyAppliedRotatedAt     = "appliedRotatedAt"
	secretDataKeyAppliedOldAccessKey  = "appliedOldAccessKey"
	// Provisioning marker: written before provisioning a rotation. If a retry
	// still sees the marker without pending credentials, a previous
	// provisioning attempt may have orphaned backend credentials (e.g. an
	// IONOS key created but never persisted).
	secretDataKeyProvisioningRotationNonce = "provisioningRotationNonce"
)

// S3BucketReconciler reconciles a S3Bucket object
type S3BucketReconciler struct {
	client.Client
	Scheme          *runtime.Scheme
	logger          *zap.SugaredLogger
	S3ClientFactory s3client.S3ClientFactory
}

//nolint:dupl // Each controller has type-specific HandleError for status updates
func (r *S3BucketReconciler) HandleError(s3Bucket *s3oditservicesv1alpha1.S3Bucket, err error) (ctrl.Result, error) {
	r.logger.Errorw("Failed to reconcile S3Bucket", "name", s3Bucket.Name, "namespace", s3Bucket.Namespace, "error", err)
	s3Bucket.Status = s3oditservicesv1alpha1.S3BucketStatus{
		CrStatus: s3oditservicesv1alpha1.CrStatus{
			State:             s3oditservicesv1alpha1.StateFailed,
			LastAction:        s3Bucket.Status.LastAction,
			LastMessage:       fmt.Sprintf("Failed to reconcile S3Bucket: %v", err),
			LastReconcileTime: time.Now().Format(time.RFC3339),
			CurrentRetries:    s3Bucket.Status.CurrentRetries + 1,
		},
		Name:    s3Bucket.Status.Name,
		Created: s3Bucket.Status.Created,
	}
	updateErr := r.Status().Update(context.Background(), s3Bucket)
	if updateErr != nil {
		r.logger.Errorw("Failed to update S3Bucket status", "name", s3Bucket.Name, "namespace", s3Bucket.Namespace, "error", updateErr)
		return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
	}
	r.logger.Infow("Requeue S3Bucket", "name", s3Bucket.Name, "namespace", s3Bucket.Namespace)
	return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
}

// +kubebuilder:rbac:groups=s3.odit.services,resources=s3buckets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=s3.odit.services,resources=s3buckets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=s3.odit.services,resources=s3buckets/finalizers,verbs=update

//nolint:gocyclo // Sequential reconcile steps with per-step error handling; splitting would obscure the reconcile flow.
func (r *S3BucketReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {

	r.logger.Infow("Reconciling S3Bucket", "name", req.Name, "namespace", req.Namespace)
	s3Bucket := &s3oditservicesv1alpha1.S3Bucket{}
	err := r.Get(ctx, req.NamespacedName, s3Bucket)
	if err != nil {
		if client.IgnoreNotFound(err) == nil {
			r.logger.Infow("S3Bucket resource not found, nothing to do", "name", req.Name, "namespace", req.Namespace)
			return ctrl.Result{}, nil
		}
		r.logger.Errorw("Failed to get S3Bucket resource", "name", req.Name, "namespace", req.Namespace, "error", err)
		return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
	}

	s3Bucket.Status = s3oditservicesv1alpha1.S3BucketStatus{
		CrStatus: s3oditservicesv1alpha1.CrStatus{
			State:             s3oditservicesv1alpha1.StateReconciling,
			LastAction:        s3oditservicesv1alpha1.ActionUnknown,
			CurrentRetries:    s3Bucket.Status.CurrentRetries,
			LastReconcileTime: time.Now().Format(time.RFC3339),
		},
		Name:    s3Bucket.Status.Name,
		Created: s3Bucket.Status.Created,
	}
	err = r.Status().Update(ctx, s3Bucket)
	if err != nil {
		r.logger.Errorw("Failed to update S3Bucket resource status", "name", req.Name, "namespace", req.Namespace, "error", err)
		return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
	}

	if !controllerutil.ContainsFinalizer(s3Bucket, "s3.odit.services/bucket") {
		controllerutil.AddFinalizer(s3Bucket, "s3.odit.services/bucket")
		err := r.Update(ctx, s3Bucket)
		if err != nil {
			r.logger.Errorw("Failed to add finalizer to S3Bucket resource", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3Bucket, err)
		}
	}

	s3Server, err := s3client.GetS3ServerObject(s3Bucket.Spec.ServerRef, r.Client)
	if err != nil {
		r.logger.Errorw("Failed to get S3Server object", "name", req.Name, "namespace", req.Namespace, "error", err)
		return r.HandleError(s3Bucket, err)
	}

	s3Client, err := s3client.GetS3ClientFromS3Server(s3Bucket.Spec.ServerRef, r.S3ClientFactory, r.Client)
	if err != nil {
		r.logger.Errorw("Failed to get S3Client from S3Server", "name", req.Name, "namespace", req.Namespace, "error", err)
		return r.HandleError(s3Bucket, err)
	}

	s3AdminClient, err := s3client.GetS3AdminClientFromS3Server(s3Bucket.Spec.ServerRef, r.S3ClientFactory, r.Client)
	if err != nil {
		r.logger.Errorw("Failed to get S3AdminClient from S3Server", "name", req.Name, "namespace", req.Namespace, "error", err)
		return r.HandleError(s3Bucket, err)
	}

	var bucketName string
	if s3Bucket.Status.Name != "" {
		bucketName = s3Bucket.Status.Name
	} else if !s3Bucket.Spec.DisableNameGeneration {
		r.logger.Debugw("Generating bucket name", "name", s3Bucket.Name, "namespace", s3Bucket.Namespace)
		nanoID, err := gonanoid.Generate("abcdefghijklmnopqrstuvwxyz0123456789", 21)
		if err != nil {
			r.logger.Errorw("Failed to generate bucket name", "name", s3Bucket.Name, "error", err)
			return r.HandleError(s3Bucket, err)
		}
		bucketPrefix := fmt.Sprintf("%s-%s", s3Bucket.Name, s3Bucket.Namespace)
		var truncateAt int
		if len(bucketPrefix) > 39 {
			truncateAt = 39
		} else {
			truncateAt = len(bucketPrefix)
		}
		bucketName = fmt.Sprintf("%s-%s", bucketPrefix[0:truncateAt], nanoID)
	} else {
		r.logger.Debugw("Using bucket name from spec", "name", s3Bucket.Name, "namespace", s3Bucket.Namespace)
		bucketName = s3Bucket.Name
	}
	s3Bucket.Status.Name = bucketName

	bucketExists, err := s3Client.BucketExists(context.Background(), bucketName)
	if err != nil {
		r.logger.Errorw("Failed to check if bucket exists", "name", s3Bucket.Name, "bucketName", bucketName, "error", err)
		return r.HandleError(s3Bucket, err)
	}

	if s3Bucket.DeletionTimestamp != nil {
		r.logger.Infow("Deleting s3Bucket", "name", req.Name, "namespace", req.Namespace)
		s3Bucket.Status.LastAction = s3oditservicesv1alpha1.ActionDelete
		err = r.Status().Update(ctx, s3Bucket)
		if err != nil {
			r.logger.Errorw("Failed to update s3Bucket status", "name", req.Name, "namespace", req.Namespace, "error", err)
			return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
		}

		if !bucketExists {
			r.logger.Debugw("Bucket does not exist", "name", req.Name, "namespace", req.Namespace)
		} else if s3Bucket.Spec.SoftDelete {
			r.logger.Debugw("Soft delete is enabled", "name", req.Name, "namespace", req.Namespace)
		} else {
			r.logger.Debugw("Removing bucket", "name", req.Name, "namespace", req.Namespace)
			err := s3Client.RemoveBucket(context.Background(), bucketName)
			if err != nil {
				r.logger.Errorw("Failed to remove bucket", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3Bucket, err)
			}
		}

		secret, err := getSecret(ctx, r.Client, req.Namespace, fmt.Sprintf("%s-bkt", s3Bucket.Name))
		if err != nil {
			if client.IgnoreNotFound(err) != nil {
				r.logger.Errorw("Failed to get secret", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3Bucket, err)
			}
			r.logger.Infow("Secret already gone, continuing deletion", "name", req.Name, "namespace", req.Namespace)
		}
		if secret != nil {
			r.logger.Debugw("Removing secret", "name", req.Name, "namespace", req.Namespace)
			err = r.Delete(ctx, secret)
			if err != nil {
				if client.IgnoreNotFound(err) != nil {
					r.logger.Errorw("Failed to remove secret", "name", req.Name, "namespace", req.Namespace, "error", err)
					return r.HandleError(s3Bucket, err)
				}
				r.logger.Infow("Secret already gone", "name", req.Name, "namespace", req.Namespace)
			}
		}

		if s3Bucket.Spec.CreateUserFromTemplate != "" {
			r.logger.Debugw("Removing policy", "name", req.Name, "namespace", req.Namespace)
			err := r.Delete(ctx, &s3oditservicesv1alpha1.S3Policy{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s3Bucket.Name,
					Namespace: req.Namespace,
				},
			})
			if err != nil {
				if client.IgnoreNotFound(err) != nil {
					r.logger.Errorw("Failed to remove policy", "name", req.Name, "namespace", req.Namespace, "error", err)
					return r.HandleError(s3Bucket, err)
				}
				r.logger.Infow("Policy already gone", "name", req.Name, "namespace", req.Namespace)
			}

			r.logger.Debugw("Removing user", "name", req.Name, "namespace", req.Namespace)
			err = r.Delete(ctx, &s3oditservicesv1alpha1.S3User{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s3Bucket.Name,
					Namespace: req.Namespace,
				},
			})
			if err != nil {
				if client.IgnoreNotFound(err) != nil {
					r.logger.Errorw("Failed to remove user", "name", req.Name, "namespace", req.Namespace, "error", err)
					return r.HandleError(s3Bucket, err)
				}
				r.logger.Infow("User already gone", "name", req.Name, "namespace", req.Namespace)
			}
		}

		controllerutil.RemoveFinalizer(s3Bucket, "s3.odit.services/bucket")
		err = r.Update(ctx, s3Bucket)
		if err != nil {
			r.logger.Errorw("Failed to remove finalizer from s3Bucket resource", "name", req.Name, "namespace", req.Namespace, "error", err)
			return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
		}
		r.logger.Infow("Finished reconciling s3Bucket", "name", req.Name, "namespace", req.Namespace, "bucketName", bucketName)
		return ctrl.Result{}, nil
	}

	if !bucketExists {
		s3Bucket.Status.LastAction = s3oditservicesv1alpha1.ActionCreate
		err = s3Client.MakeBucket(context.Background(), bucketName, minio.MakeBucketOptions{
			Region:        s3Bucket.Spec.Region,
			ObjectLocking: s3Bucket.Spec.ObjectLocking,
		})
		if err != nil {
			r.logger.Errorw("Failed to create bucket", "name", s3Bucket.Name, "bucketName", bucketName, "error", err)
			return r.HandleError(s3Bucket, err)
		}
		s3Bucket.Status.Created = true

		endpointScheme := "http://"
		if s3Server.Spec.TLS {
			endpointScheme = "https://"
		}
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fmt.Sprintf("%s-bkt", s3Bucket.Name),
				Namespace: req.Namespace,
			},
			StringData: map[string]string{
				secretDataKeyBucketName:  bucketName,
				secretDataKeyEndpoint:    s3Server.Spec.Endpoint,
				secretDataKeyEndpointURL: endpointScheme + s3Server.Spec.Endpoint,
				secretDataKeyRegion:      s3Bucket.Spec.Region,
				secretDataKeyTLS:         strconv.FormatBool(s3Server.Spec.TLS),
			},
		}
		err = r.Create(ctx, secret)
		if err != nil {
			r.logger.Errorw("Failed to create secret", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3Bucket, err)
		}
	} else {
		s3Bucket.Status.LastAction = s3oditservicesv1alpha1.ActionUpdate

		var secret *corev1.Secret
		endpointScheme := "http://"
		if s3Server.Spec.TLS {
			endpointScheme = "https://"
		}
		secret, err = getSecret(ctx, r.Client, req.Namespace, fmt.Sprintf("%s-bkt", s3Bucket.Name))
		if err != nil {
			r.logger.Warnw("Failed to get secret - create", "name", req.Name, "namespace", req.Namespace, "error", err)
			secret = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("%s-bkt", s3Bucket.Name),
					Namespace: req.Namespace,
				},
				StringData: map[string]string{
					secretDataKeyBucketName:  bucketName,
					secretDataKeyEndpoint:    s3Server.Spec.Endpoint,
					secretDataKeyEndpointURL: endpointScheme + s3Server.Spec.Endpoint,
					secretDataKeyRegion:      s3Bucket.Spec.Region,
					secretDataKeyTLS:         strconv.FormatBool(s3Server.Spec.TLS),
				},
			}
			err = r.Create(ctx, secret)
			if err != nil {
				r.logger.Errorw("Failed to create secret - create", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3Bucket, err)
			}
			r.logger.Infow("Created secret for bucket", "name", req.Name, "namespace", req.Namespace)
		} else {
			secret.StringData = map[string]string{
				secretDataKeyBucketName:  bucketName,
				secretDataKeyEndpoint:    s3Server.Spec.Endpoint,
				secretDataKeyEndpointURL: endpointScheme + s3Server.Spec.Endpoint,
				secretDataKeyRegion:      s3Bucket.Spec.Region,
				secretDataKeyTLS:         strconv.FormatBool(s3Server.Spec.TLS),
			}
			err = r.Update(ctx, secret)
			if err != nil {
				r.logger.Errorw("Failed to update secret", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3Bucket, err)
			}
			r.logger.Infow("Updated secret for bucket", "name", req.Name, "namespace", req.Namespace)
		}

		err = r.Status().Update(ctx, s3Bucket)
		if err != nil {
			r.logger.Errorw("Failed to update s3Bucket status", "name", req.Name, "namespace", req.Namespace, "error", err)
			return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
		}
	}

	if s3Bucket.Spec.CreateUserFromTemplate != "" {
		r.logger.Infow("Create policy for bucket", "name", req.Name, "namespace", req.Namespace, "template", s3Bucket.Spec.CreateUserFromTemplate)

		var policyContent string
		switch s3Bucket.Spec.CreateUserFromTemplate {
		case "readwrite":
			policyContent = fmt.Sprintf(PolicyReadWrite, bucketName, bucketName)
		default:
			return r.HandleError(s3Bucket, fmt.Errorf("unknown template: %s", s3Bucket.Spec.CreateUserFromTemplate))
		}

		if s3Server.Spec.Type != "ionos" {
			policyExists := false
			policy := &s3oditservicesv1alpha1.S3Policy{}
			err = r.Get(ctx, client.ObjectKey{
				Namespace: req.Namespace,
				Name:      s3Bucket.Name,
			}, policy)
			if err == nil {
				r.logger.Debugw("Policy already exists", "name", req.Name, "namespace", req.Namespace)
				policyExists = true
			} else if client.IgnoreNotFound(err) != nil {
				r.logger.Errorw("Failed to get policy", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3Bucket, err)
			}

			if !policyExists {
				err := r.Create(ctx, &s3oditservicesv1alpha1.S3Policy{
					ObjectMeta: metav1.ObjectMeta{
						Name:      s3Bucket.Name,
						Namespace: req.Namespace,
						Labels: map[string]string{
							"bucket":   s3Bucket.Name,
							"template": s3Bucket.Spec.CreateUserFromTemplate,
							"owner":    s3Bucket.Name,
						},
					},
					Spec: s3oditservicesv1alpha1.S3PolicySpec{
						ServerRef:     s3Bucket.Spec.ServerRef,
						PolicyContent: policyContent,
					},
				})
				if err != nil {
					r.logger.Errorw("Failed to create policy", "name", req.Name, "namespace", req.Namespace, "error", err)
					return r.HandleError(s3Bucket, err)
				}
				r.logger.Infow("Finished creating policy", "name", req.Name, "namespace", req.Namespace)
			} else {
				policy.Spec.PolicyContent = policyContent
				err := r.Update(ctx, policy)
				if err != nil {
					r.logger.Errorw("Failed to update policy", "name", req.Name, "namespace", req.Namespace, "error", err)
					return r.HandleError(s3Bucket, err)
				}
				r.logger.Infow("Finished updating policy", "name", req.Name, "namespace", req.Namespace)
			}
		}

		userExists := false
		user := &s3oditservicesv1alpha1.S3User{}
		err = r.Get(ctx, client.ObjectKey{
			Namespace: req.Namespace,
			Name:      s3Bucket.Name,
		}, user)
		if err == nil {
			r.logger.Debugw("User already exists", "name", req.Name, "namespace", req.Namespace)
			userExists = true
		} else if client.IgnoreNotFound(err) != nil {
			r.logger.Errorw("Failed to get user", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3Bucket, err)
		}

		if !userExists {
			r.logger.Infow("Create user for bucket", "name", req.Name, "namespace", req.Namespace, "template", s3Bucket.Spec.CreateUserFromTemplate)
			err = r.Create(ctx, &s3oditservicesv1alpha1.S3User{
				ObjectMeta: metav1.ObjectMeta{
					Name:      s3Bucket.Name,
					Namespace: req.Namespace,
					Labels: map[string]string{
						"bucket":   s3Bucket.Name,
						"template": s3Bucket.Spec.CreateUserFromTemplate,
						"owner":    s3Bucket.Name,
					},
				},
				Spec: s3oditservicesv1alpha1.S3UserSpec{
					ServerRef:  s3Bucket.Spec.ServerRef,
					PolicyRefs: []string{s3Bucket.Name},
				},
			})
			if err != nil {
				r.logger.Errorw("Failed to create user", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3Bucket, err)
			}
			r.logger.Infow("Finished creating user", "name", req.Name, "namespace", req.Namespace)
		} else {
			r.logger.Infow("User already exists", "name", req.Name, "namespace", req.Namespace)
		}
	}

	if s3Server.Spec.Type == "ionos" {
		r.logger.Infow("Creating Ionos policy for bucket", "name", req.Name, "namespace", req.Namespace, "bucketName", bucketName)

		// Wait for user secret to be generated and extract the user identifier
		userSecret, err := r.waitForUserSecret(ctx, req.Namespace, s3Bucket.Name)
		if err != nil {
			r.logger.Errorw("Failed to get user secret", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3Bucket, err)
		}

		uid, exists := userSecret.Data[secretDataKeyIdentifier]
		if !exists {
			r.logger.Errorw("User identifier not found in secret", "name", req.Name, "namespace", req.Namespace)
			return r.HandleError(s3Bucket, fmt.Errorf("user identifier not found in secret"))
		}
		userID := strings.TrimSpace(string(uid))
		r.logger.Infow("User identifier found", "name", req.Name, "namespace", req.Namespace, "identifier", userID)

		// IONOS contract-owned buckets expect the Contract User ID as principal:
		// arn:aws:iam:::user/<contractNumber>:<userUUID> (see IONOS bucket policy
		// examples). A plain user UUID matches no principal, so prefix it.
		// Prefer providerOptions.contractNumber, fall back to a lookup via the
		// Cloud API when the admin client can resolve it.
		contractNumber := s3client.IonosContractNumberFromProviderOptions(s3Server.Spec.ProviderOptions)
		if contractNumber == "" {
			if ionosAdminClient, ok := s3AdminClient.(*s3client.IonosAdminClient); ok {
				resolved, resolveErr := ionosAdminClient.ResolveContractNumber(ctx)
				if resolveErr != nil {
					r.logger.Errorw("Failed to resolve Ionos contract number", "name", req.Name, "namespace", req.Namespace, "error", resolveErr)
					return r.HandleError(s3Bucket, fmt.Errorf("ionos contract number not configured (providerOptions.contractNumber) and auto-detection failed: %w", resolveErr))
				}
				contractNumber = resolved
			}
		}
		if contractNumber == "" {
			return r.HandleError(s3Bucket, fmt.Errorf("ionos contract number not configured: set providerOptions.contractNumber on the S3Server"))
		}
		err = s3AdminClient.MakePolicy(ctx, bucketName, BuildIonosBucketPolicy(contractNumber, userID, bucketName))
		if err != nil {
			r.logger.Errorw("Failed to create Ionos policy for bucket", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3Bucket, err)
		}
		r.logger.Infow("Finished creating Ionos policy for bucket", "name", req.Name, "namespace", req.Namespace)
	}

	r.logger.Infow("Finished reconciling s3Bucket", "name", req.Name, "namespace", req.Namespace, "bucketName", bucketName)
	s3Bucket.Status = s3oditservicesv1alpha1.S3BucketStatus{
		CrStatus: s3oditservicesv1alpha1.CrStatus{
			State:             s3oditservicesv1alpha1.StateSuccess,
			LastAction:        s3Bucket.Status.LastAction,
			LastMessage:       "S3Bucket is ready",
			LastReconcileTime: time.Now().Format(time.RFC3339),
			CurrentRetries:    0,
		},
		Name:    s3Bucket.Status.Name,
		Created: true,
	}

	err = r.Status().Update(ctx, s3Bucket)
	if err != nil {
		r.logger.Errorw("Failed to update s3Bucket status", "name", req.Name, "namespace", req.Namespace, "error", err)
		return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
	}

	return ctrl.Result{
		RequeueAfter: 5 * time.Minute,
	}, nil
}

func (r *S3BucketReconciler) waitForUserSecret(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
	secretName := fmt.Sprintf("%s-s3creds", name)
	secret := &corev1.Secret{}

	for i := 0; i < 30; i++ { // Wait up to 5 minutes (30 * 10s)
		err := r.Get(ctx, client.ObjectKey{
			Namespace: namespace,
			Name:      secretName,
		}, secret)
		if err == nil {
			// Check if the secret has the required data
			if _, exists := secret.Data[secretDataKeyIdentifier]; exists {
				return secret, nil
			}
		}

		time.Sleep(10 * time.Second)
	}

	return nil, fmt.Errorf("timeout waiting for user secret %s in namespace %s", secretName, namespace)
}

// SetupWithManager sets up the controller with the Manager.
func (r *S3BucketReconciler) SetupWithManager(mgr ctrl.Manager) error {
	logLevel := os.Getenv("LOG_LEVEL")
	if logLevel == "" {
		logLevel = "INFO"
	}

	var zapLogLevel zapcore.Level
	err := zapLogLevel.UnmarshalText([]byte(strings.ToLower(logLevel)))
	if err != nil {
		zapLogLevel = zapcore.InfoLevel
	}

	zapConfig := zap.NewProductionConfig()
	zapConfig.Level = zap.NewAtomicLevelAt(zapLogLevel)
	zapLogger, _ := zapConfig.Build()
	defer func() { _ = zapLogger.Sync() }()
	r.logger = zapLogger.Sugar()

	r.S3ClientFactory = &s3client.S3ClientFactoryDefault{}

	return ctrl.NewControllerManagedBy(mgr).
		For(&s3oditservicesv1alpha1.S3Bucket{}).
		WithEventFilter(predicate.Or(predicate.GenerationChangedPredicate{}, predicate.LabelChangedPredicate{})).
		Complete(r)
}
