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
	"strings"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	s3oditservicesv1alpha1 "github.com/odit-services/s3ops/api/v1alpha1"
	s3client "github.com/odit-services/s3ops/internal/services/s3client"
	corev1 "k8s.io/api/core/v1"
)

// s3UserCredentials holds the active credentials of an S3User as stored in
// the user secret.
type s3UserCredentials struct {
	AccessKey  string
	SecretKey  string
	Identifier string
}

// S3UserReconciler reconciles a S3User object
type S3UserReconciler struct {
	client.Client
	Scheme          *runtime.Scheme
	logger          *zap.SugaredLogger
	S3ClientFactory s3client.S3ClientFactory
}

//nolint:dupl // Each controller has type-specific HandleError for status updates
func (r *S3UserReconciler) HandleError(s3User *s3oditservicesv1alpha1.S3User, err error) (ctrl.Result, error) {
	r.logger.Errorw("Failed to reconcile s3User", "name", s3User.Name, "namespace", s3User.Namespace, "error", err)
	s3User.Status = s3oditservicesv1alpha1.S3UserStatus{
		CrStatus: s3oditservicesv1alpha1.CrStatus{
			State:             s3oditservicesv1alpha1.StateFailed,
			LastAction:        s3User.Status.LastAction,
			LastMessage:       fmt.Sprintf("Failed to reconcile s3User: %v", err),
			LastReconcileTime: time.Now().Format(time.RFC3339),
			CurrentRetries:    s3User.Status.CurrentRetries + 1,
		},
		SecretRef:             s3User.Status.SecretRef,
		Created:               s3User.Status.Created,
		ProviderMeta:          s3User.Status.ProviderMeta,
		UserIdentifier:        s3User.Status.UserIdentifier,
		ObservedRotationNonce: s3User.Status.ObservedRotationNonce,
		LastRotatedAt:         s3User.Status.LastRotatedAt,
	}
	updateErr := r.Status().Update(context.Background(), s3User)
	if updateErr != nil {
		r.logger.Errorw("Failed to update s3User status", "name", s3User.Name, "namespace", s3User.Namespace, "error", updateErr)
		return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
	}
	r.logger.Infow("Requeue s3User", "name", s3User.Name, "namespace", s3User.Namespace)
	return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
}

// mutateUserSecretData re-reads the user secret, applies mutate to its Data,
// and writes it back. Re-reading keeps every write based on fresh state.
func (r *S3UserReconciler) mutateUserSecretData(ctx context.Context, s3User *s3oditservicesv1alpha1.S3User, mutate func(map[string][]byte)) error {
	current, err := getSecret(ctx, r.Client, s3User.Namespace, s3User.Status.SecretRef)
	if err != nil {
		return err
	}
	if current.Data == nil {
		current.Data = map[string][]byte{}
	}
	mutate(current.Data)
	current.StringData = nil
	return r.Update(ctx, current)
}

// parseAppliedRotatedAt parses the rotation timestamp recorded in the secret.
// It falls back to now when the value is missing or unparsable so status
// repair never fails on a cosmetic field.
func parseAppliedRotatedAt(raw string) *metav1.Time {
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		t := metav1.NewTime(parsed)
		return &t
	}
	t := metav1.NewTime(time.Now())
	return &t
}

// hasPendingRotation reports whether the secret holds a provisioned but
// unfinished rotation for any nonce.
func hasPendingRotation(data map[string][]byte) bool {
	return string(data[secretDataKeyPendingRotationNonce]) != "" &&
		string(data[secretDataKeyPendingAccessKey]) != "" &&
		string(data[secretDataKeyPendingSecretKey]) != ""
}

// reconcileCredentialRotation runs a crash-safe credential rotation.
//
// Protocol (all backend calls idempotent, every step resumable):
//  1. provision new credentials and persist them as pending* in the secret
//     (active credentials untouched), guarded by a provisioning marker;
//  2. activate them at the backend (MinIO/RustFS in-place, IONOS no-op);
//  3. commit: switch the active secret keys and record applied* including the
//     replaced access key (pending kept);
//  4. revoke the persisted old backend credentials (IONOS delete, others
//     no-op), so a retry after a crash revokes the right key;
//  5. finalize: clear pending*/marker and record the nonce in the status.
//
// An in-flight rotation for a previous nonce is always completed first, even
// if the trigger changed: a new nonce is handled by the next reconcile. If
// the commit already happened (applied == nonce) only the status is repaired.
func (r *S3UserReconciler) reconcileCredentialRotation(ctx context.Context, s3User *s3oditservicesv1alpha1.S3User, s3AdminClient s3client.S3AdminClient, userCreds *s3UserCredentials) error {
	data, err := r.readUserSecretData(ctx, s3User)
	if err != nil {
		return err
	}

	identifier := userCreds.Identifier
	if identifier == "" {
		identifier = s3User.Status.UserIdentifier
	}
	if identifier == "" {
		identifier = userCreds.AccessKey
	}

	// The switch already happened earlier; only the status update was lost.
	if !hasPendingRotation(data) && s3User.Spec.RotationNonce != "" && s3User.Spec.RotationNonce != s3User.Status.ObservedRotationNonce && string(data[secretDataKeyAppliedRotationNonce]) == s3User.Spec.RotationNonce {
		return r.repairRotationStatus(ctx, s3User, data, identifier, userCreds, s3User.Spec.RotationNonce)
	}

	// Complete an in-flight rotation first, regardless of the current trigger.
	// A new nonce is picked up by the next reconcile once this one finalized.
	var nonce string
	if hasPendingRotation(data) {
		nonce = string(data[secretDataKeyPendingRotationNonce])
		if s3User.Spec.RotationNonce != "" && s3User.Spec.RotationNonce != nonce {
			r.logger.Infow("Completing previous rotation before handling new nonce", "name", s3User.Name, "namespace", s3User.Namespace, "pendingNonce", nonce, "requestedNonce", s3User.Spec.RotationNonce)
		}
	} else if s3User.Spec.RotationNonce != "" && s3User.Spec.RotationNonce != s3User.Status.ObservedRotationNonce {
		nonce = s3User.Spec.RotationNonce
	} else {
		return nil
	}
	log := r.logger.With("name", s3User.Name, "namespace", s3User.Namespace, "rotationNonce", nonce)
	oldAccessKey := string(data[secretDataKeyAccessKey])

	newAccessKey, newSecretKey, err := r.ensurePendingRotationCredentials(ctx, s3User, s3AdminClient, log, data, identifier, oldAccessKey, nonce)
	if err != nil {
		return err
	}

	appliedAtStr, err := r.commitRotationCredentials(ctx, s3User, s3AdminClient, data, identifier, oldAccessKey, newAccessKey, newSecretKey, nonce)
	if err != nil {
		return err
	}

	return r.revokeAndFinalizeRotation(ctx, s3User, s3AdminClient, log, identifier, oldAccessKey, newAccessKey, newSecretKey, nonce, appliedAtStr, userCreds)
}

// readUserSecretData returns a fresh copy of the user secret's Data.
func (r *S3UserReconciler) readUserSecretData(ctx context.Context, s3User *s3oditservicesv1alpha1.S3User) (map[string][]byte, error) {
	current, err := getSecret(ctx, r.Client, s3User.Namespace, s3User.Status.SecretRef)
	if err != nil {
		return nil, err
	}
	if current.Data == nil {
		return map[string][]byte{}, nil
	}
	return current.Data, nil
}

// ensurePendingRotationCredentials returns provisioned credentials for the
// nonce, resuming from persisted pending state when it matches, else
// provisioning fresh under a provisioning marker.
func (r *S3UserReconciler) ensurePendingRotationCredentials(ctx context.Context, s3User *s3oditservicesv1alpha1.S3User, s3AdminClient s3client.S3AdminClient, log *zap.SugaredLogger, data map[string][]byte, identifier, oldAccessKey, nonce string) (string, string, error) {
	if hasPendingRotation(data) && string(data[secretDataKeyPendingRotationNonce]) == nonce {
		log.Infow("Resuming rotation from persisted pending credentials")
		return string(data[secretDataKeyPendingAccessKey]), string(data[secretDataKeyPendingSecretKey]), nil
	}

	r.warnOnInterruptedProvisioning(ctx, s3AdminClient, log, data, identifier, oldAccessKey, nonce)
	if err := r.mutateUserSecretData(ctx, s3User, func(data map[string][]byte) {
		data[secretDataKeyProvisioningRotationNonce] = []byte(nonce)
	}); err != nil {
		return "", "", err
	}

	log.Infow("Provisioning rotated S3User credentials")
	newAccessKey, newSecretKey, err := s3AdminClient.ProvisionRotatedCredentials(ctx, identifier, oldAccessKey)
	if err != nil {
		return "", "", err
	}
	if err := r.mutateUserSecretData(ctx, s3User, func(data map[string][]byte) {
		data[secretDataKeyPendingAccessKey] = []byte(newAccessKey)
		data[secretDataKeyPendingSecretKey] = []byte(newSecretKey)
		data[secretDataKeyPendingRotationNonce] = []byte(nonce)
		data[secretDataKeyPendingOldAccessKey] = []byte(oldAccessKey)
		delete(data, secretDataKeyProvisioningRotationNonce)
	}); err != nil {
		// The backend may already hold the new credentials while they
		// are untracked: compensate best-effort (no-op for backends
		// without server-side provisioning) so a retry provisions clean.
		if revErr := s3AdminClient.RevokeOldCredentials(ctx, identifier, newAccessKey, oldAccessKey); revErr != nil {
			log.Warnw("Failed to clean up untracked provisioned credentials after persist failure", "error", revErr)
		}
		return "", "", err
	}
	return newAccessKey, newSecretKey, nil
}

// warnOnInterruptedProvisioning warns when a previous provisioning attempt
// for the nonce may have created backend credentials without persisting them
// (e.g. an IONOS key when the process crashed between POST and secret
// write). Unknown keys are never deleted automatically: they cannot be
// attributed safely.
func (r *S3UserReconciler) warnOnInterruptedProvisioning(ctx context.Context, s3AdminClient s3client.S3AdminClient, log *zap.SugaredLogger, data map[string][]byte, identifier, oldAccessKey, nonce string) {
	if string(data[secretDataKeyProvisioningRotationNonce]) != nonce {
		return
	}
	log.Warnw("Previous provisioning may have orphaned backend credentials; provisioning again")
	ionos, ok := s3AdminClient.(*s3client.IonosAdminClient)
	if !ok {
		return
	}
	ids, err := ionos.ListS3KeyIDs(ctx, identifier)
	if err != nil {
		log.Warnw("Failed to list IONOS S3 keys for orphan detection", "error", err)
		return
	}
	log.Warnw("Existing IONOS S3 keys; unexpected keys may be orphans of the interrupted provisioning", "keys", ids, "activeKey", oldAccessKey)
}

// commitRotationCredentials activates the provisioned credentials at the
// backend and switches the active secret keys if that has not happened yet.
// Re-running the commit writes the same values, so retries are safe. It
// returns the recorded rotation timestamp.
func (r *S3UserReconciler) commitRotationCredentials(ctx context.Context, s3User *s3oditservicesv1alpha1.S3User, s3AdminClient s3client.S3AdminClient, data map[string][]byte, identifier, oldAccessKey, newAccessKey, newSecretKey, nonce string) (string, error) {
	appliedAtStr := string(data[secretDataKeyAppliedRotatedAt])
	if string(data[secretDataKeyAppliedRotationNonce]) == nonce && string(data[secretDataKeyAccessKey]) == newAccessKey && string(data[secretDataKeySecretKey]) == newSecretKey {
		return appliedAtStr, nil
	}
	if err := s3AdminClient.ActivateRotatedCredentials(ctx, identifier, oldAccessKey, newAccessKey, newSecretKey); err != nil {
		return "", err
	}
	appliedAtStr = time.Now().UTC().Format(time.RFC3339)
	if err := r.mutateUserSecretData(ctx, s3User, func(data map[string][]byte) {
		data[secretDataKeyAccessKey] = []byte(newAccessKey)
		data[secretDataKeySecretKey] = []byte(newSecretKey)
		data[secretDataKeyAppliedRotationNonce] = []byte(nonce)
		data[secretDataKeyAppliedRotatedAt] = []byte(appliedAtStr)
		data[secretDataKeyAppliedOldAccessKey] = []byte(oldAccessKey)
	}); err != nil {
		return "", err
	}
	return appliedAtStr, nil
}

// revokeAndFinalizeRotation revokes the persisted old backend credentials,
// clears pending state and records the nonce in the status. The old key
// comes from the secret: after a crash between commit and revoke the
// in-memory active key is already the new one.
func (r *S3UserReconciler) revokeAndFinalizeRotation(ctx context.Context, s3User *s3oditservicesv1alpha1.S3User, s3AdminClient s3client.S3AdminClient, log *zap.SugaredLogger, identifier, oldAccessKey, newAccessKey, newSecretKey, nonce, appliedAtStr string, userCreds *s3UserCredentials) error {
	revokedOldAccessKey := oldAccessKey
	if fresh, err := getSecret(ctx, r.Client, s3User.Namespace, s3User.Status.SecretRef); err == nil {
		if persisted := string(fresh.Data[secretDataKeyAppliedOldAccessKey]); persisted != "" {
			revokedOldAccessKey = persisted
		}
	}
	if err := s3AdminClient.RevokeOldCredentials(ctx, identifier, revokedOldAccessKey, newAccessKey); err != nil {
		return fmt.Errorf("rotation of %q to new credentials succeeded but revoking the old credentials failed: %w", nonce, err)
	}

	if err := r.mutateUserSecretData(ctx, s3User, func(data map[string][]byte) {
		delete(data, secretDataKeyPendingAccessKey)
		delete(data, secretDataKeyPendingSecretKey)
		delete(data, secretDataKeyPendingRotationNonce)
		delete(data, secretDataKeyPendingOldAccessKey)
		delete(data, secretDataKeyProvisioningRotationNonce)
	}); err != nil {
		return err
	}

	userCreds.AccessKey = newAccessKey
	userCreds.SecretKey = newSecretKey
	userCreds.Identifier = identifier

	s3User.Status.ObservedRotationNonce = nonce
	s3User.Status.LastRotatedAt = parseAppliedRotatedAt(appliedAtStr)
	s3User.Status.LastAction = s3oditservicesv1alpha1.ActionRotate
	// Keep UserIdentifier/ProviderMeta stable: the identifier does not
	// change across rotation for any backend.
	if s3User.Status.UserIdentifier == "" {
		s3User.Status.UserIdentifier = identifier
	}
	if err := r.Status().Update(ctx, s3User); err != nil {
		return err
	}
	log.Infow("S3User credentials rotated")
	return nil
}

// repairRotationStatus records a previously committed rotation in the status
// without touching the backend or the secret.
func (r *S3UserReconciler) repairRotationStatus(ctx context.Context, s3User *s3oditservicesv1alpha1.S3User, data map[string][]byte, identifier string, userCreds *s3UserCredentials, nonce string) error {
	r.logger.Infow("Rotation already committed, repairing status", "name", s3User.Name, "namespace", s3User.Namespace, "rotationNonce", nonce)
	s3User.Status.ObservedRotationNonce = nonce
	s3User.Status.LastRotatedAt = parseAppliedRotatedAt(string(data[secretDataKeyAppliedRotatedAt]))
	s3User.Status.LastAction = s3oditservicesv1alpha1.ActionRotate
	if s3User.Status.UserIdentifier == "" {
		s3User.Status.UserIdentifier = identifier
	}
	userCreds.AccessKey = string(data[secretDataKeyAccessKey])
	userCreds.SecretKey = string(data[secretDataKeySecretKey])
	userCreds.Identifier = identifier
	return r.Status().Update(ctx, s3User)
}

// +kubebuilder:rbac:groups=s3.odit.services,resources=s3users,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=s3.odit.services,resources=s3users/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=s3.odit.services,resources=s3users/finalizers,verbs=update
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;update;patch;delete

//nolint:gocyclo // Sequential reconcile steps with per-step error handling; splitting would obscure the reconcile flow.
func (r *S3UserReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {

	r.logger.Infow("Reconciling S3User", "name", req.Name, "namespace", req.Namespace)

	s3User := &s3oditservicesv1alpha1.S3User{}
	err := r.Get(ctx, req.NamespacedName, s3User)
	if err != nil {
		if client.IgnoreNotFound(err) == nil {
			r.logger.Infow("S3User resource not found, nothing to do", "name", req.Name, "namespace", req.Namespace)
			return ctrl.Result{}, nil
		}
		r.logger.Errorw("Failed to get S3User resource", "name", req.Name, "namespace", req.Namespace, "error", err)
		return r.HandleError(s3User, err)
	}

	s3User.Status = s3oditservicesv1alpha1.S3UserStatus{
		CrStatus: s3oditservicesv1alpha1.CrStatus{
			State:             s3oditservicesv1alpha1.StateReconciling,
			LastAction:        s3oditservicesv1alpha1.ActionUnknown,
			LastMessage:       fmt.Sprintf("Reconciling S3User %s", s3User.Name),
			LastReconcileTime: time.Now().Format(time.RFC3339),
			CurrentRetries:    s3User.Status.CurrentRetries,
		},
		SecretRef:             s3User.Status.SecretRef,
		Created:               s3User.Status.Created,
		ProviderMeta:          s3User.Status.ProviderMeta,
		UserIdentifier:        s3User.Status.UserIdentifier,
		ObservedRotationNonce: s3User.Status.ObservedRotationNonce,
		LastRotatedAt:         s3User.Status.LastRotatedAt,
	}
	err = r.Status().Update(ctx, s3User)
	if err != nil {
		r.logger.Errorw("Failed to update S3User resource status", "name", req.Name, "namespace", req.Namespace, "error", err)
		return r.HandleError(s3User, err)
	}

	if !controllerutil.ContainsFinalizer(s3User, "s3.odit.services/user") {
		controllerutil.AddFinalizer(s3User, "s3.odit.services/user")
		err := r.Update(ctx, s3User)
		if err != nil {
			r.logger.Errorw("Failed to add finalizer to s3User resource", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3User, err)
		}
	}

	s3AdminClient, err := s3client.GetS3AdminClientFromS3Server(s3User.Spec.ServerRef, r.S3ClientFactory, r.Client)
	if err != nil {
		r.logger.Errorw("Failed to create S3 admin client for S3User", "name", req.Name, "namespace", req.Namespace, "error", err)
		return r.HandleError(s3User, err)
	}

	var secret *corev1.Secret
	var userCreds s3UserCredentials
	if s3User.Status.SecretRef != "" {
		secret, err = getSecret(ctx, r.Client, s3User.Namespace, s3User.Status.SecretRef)
		if err != nil {
			if client.IgnoreNotFound(err) == nil && s3User.DeletionTimestamp != nil {
				r.logger.Infow("Secret already gone, continuing deletion", "name", req.Name, "namespace", req.Namespace)
				secret = nil
			} else {
				r.logger.Errorw("Failed to get secret for S3User", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3User, err)
			}
		} else {
			userCreds = s3UserCredentials{
				AccessKey:  string(secret.Data[secretDataKeyAccessKey]),
				SecretKey:  string(secret.Data[secretDataKeySecretKey]),
				Identifier: string(secret.Data[secretDataKeyIdentifier]),
			}

			if s3AdminClient.GetType() != s3client.ServerTypeIonos && s3User.Status.UserIdentifier == "" {
				s3User.Status.UserIdentifier = userCreds.AccessKey
				err = r.Status().Update(ctx, s3User)
				if err != nil {
					r.logger.Errorw("Failed to update S3User resource status with user identifier", "name", req.Name, "namespace", req.Namespace, "error", err)
					return r.HandleError(s3User, err)
				}
			}
		}
	}

	// RustFS service-account creation is not idempotent when the caller loses
	// the generated access key. Persist it before the external API call so a
	// restarted reconcile checks and completes the same account.
	if _, ok := s3AdminClient.(*s3client.RustfsAdminClient); ok && secret == nil {
		accessKey, secretKey, credentialErr := s3client.GenerateRustfsServiceAccountCredentials()
		if credentialErr != nil {
			return r.HandleError(s3User, credentialErr)
		}

		secret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fmt.Sprintf("%s-s3creds", s3User.Name),
				Namespace: s3User.Namespace,
			},
			StringData: map[string]string{
				secretDataKeyAccessKey:  accessKey,
				secretDataKeySecretKey:  secretKey,
				secretDataKeyIdentifier: accessKey,
			},
		}
		if err = upsertSecret(ctx, r.Client, secret); err != nil {
			r.logger.Errorw("Failed to persist pending RustFS user credentials", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3User, err)
		}

		s3User.Status.SecretRef = secret.Name
		s3User.Status.UserIdentifier = accessKey
		s3User.Status.ProviderMeta = accessKey
		if err = r.Status().Update(ctx, s3User); err != nil {
			r.logger.Errorw("Failed to persist pending RustFS user identifier", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3User, err)
		}
		userCreds.AccessKey = accessKey
		userCreds.SecretKey = secretKey
		userCreds.Identifier = accessKey
	}

	userExists, err := s3AdminClient.UserExists(ctx, userCreds.Identifier)
	if err != nil {
		r.logger.Errorw("Failed to check if user exists", "name", req.Name, "namespace", req.Namespace, "error", err)
		return r.HandleError(s3User, err)
	}

	if s3User.DeletionTimestamp != nil {
		s3User.Status.LastAction = s3oditservicesv1alpha1.ActionDelete
		err = r.Status().Update(ctx, s3User)
		if err != nil {
			r.logger.Errorw("Failed to update S3User resource status", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3User, err)
		}

		r.logger.Infow("Deleting S3User", "name", req.Name, "namespace", req.Namespace)
		if !userExists {
			r.logger.Debugw("User does not exist", "name", req.Name, "namespace", req.Namespace)
		} else {
			err := s3AdminClient.RemoveUser(ctx, userCreds.Identifier)
			if err != nil {
				r.logger.Errorw("Failed to remove user", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3User, err)
			}
		}
		if secret != nil {
			err = r.Delete(ctx, secret)
			if err != nil {
				if client.IgnoreNotFound(err) != nil {
					r.logger.Errorw("Failed to delete secret", "name", req.Name, "namespace", req.Namespace, "error", err)
					return r.HandleError(s3User, err)
				}
				r.logger.Infow("Secret already gone", "name", req.Name, "namespace", req.Namespace)
			}
		}

		controllerutil.RemoveFinalizer(s3User, "s3.odit.services/user")
		err = r.Update(ctx, s3User)
		if err != nil {
			r.logger.Errorw("Failed to remove finalizer from S3User resource", "name", req.Name, "namespace", req.Namespace, "error", err)
			return ctrl.Result{RequeueAfter: 1 * time.Minute}, err
		}
		return ctrl.Result{}, nil
	}

	if !userExists {
		r.logger.Infow("Creating user", "name", req.Name, "namespace", req.Namespace)
		s3User.Status.LastAction = s3oditservicesv1alpha1.ActionCreate
		err = r.Status().Update(ctx, s3User)
		if err != nil {
			r.logger.Errorw("Failed to update S3User resource status", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3User, err)
		}

		// For Ionos servers we use a two-phase creation flow so that the IAM user ID
		// is persisted in the CR status before the group-add and S3-key steps are
		// attempted. This ensures that a transient failure (e.g. a 504 on the
		// group-add call) does not cause an ever-growing number of orphaned IAM users:
		// on the next reconcile UserExists will find the already-created user and
		// FinalizeIonosUser will be called instead of MakeUser.
		if ionosClient, ok := s3AdminClient.(*s3client.IonosAdminClient); ok {
			pendingUserId := s3User.Status.ProviderMeta

			// If ProviderMeta holds a user ID from a previous (possibly partial)
			// creation attempt, verify that the user still exists in Ionos before
			// trying to finalize it. If it has since been deleted externally we must
			// start fresh rather than trying to finalize a ghost ID.
			if pendingUserId != "" {
				pendingExists, checkErr := ionosClient.UserExists(ctx, pendingUserId)
				if checkErr != nil {
					r.logger.Errorw("Failed to verify pending Ionos user", "name", req.Name, "namespace", req.Namespace, "error", checkErr)
					return r.HandleError(s3User, checkErr)
				}
				if !pendingExists {
					r.logger.Infow("Pending Ionos user no longer exists, starting fresh", "name", req.Name, "namespace", req.Namespace, "staleUserId", pendingUserId)
					pendingUserId = ""
					s3User.Status.ProviderMeta = ""
					if err = r.Status().Update(ctx, s3User); err != nil {
						r.logger.Errorw("Failed to clear stale ProviderMeta", "name", req.Name, "namespace", req.Namespace, "error", err)
						return r.HandleError(s3User, err)
					}
				}
			}

			if pendingUserId == "" {
				// Phase 1: create the IAM user and immediately persist its ID.
				r.logger.Infow("Creating Ionos IAM user (phase 1)", "name", req.Name, "namespace", req.Namespace)
				pendingUserId, err = ionosClient.CreateIonosUser(s3User.Name)
				if err != nil {
					r.logger.Errorw("Failed to create Ionos IAM user", "name", req.Name, "namespace", req.Namespace, "error", err)
					return r.HandleError(s3User, err)
				}
				// Persist the ID so we can resume if phase 2 fails.
				s3User.Status.ProviderMeta = pendingUserId
				if err = r.Status().Update(ctx, s3User); err != nil {
					r.logger.Errorw("Failed to persist pending Ionos user ID", "name", req.Name, "namespace", req.Namespace, "error", err)
					return r.HandleError(s3User, err)
				}
				r.logger.Infow("Ionos IAM user created, ID persisted", "name", req.Name, "namespace", req.Namespace, "userId", pendingUserId)
			} else {
				r.logger.Infow("Resuming Ionos user finalization from persisted ID", "name", req.Name, "namespace", req.Namespace, "userId", pendingUserId)
			}

			// Phase 2: add to group and create S3 key. Safe to retry.
			accessKey, secretKey, err := ionosClient.FinalizeIonosUser(ctx, pendingUserId)
			if err != nil {
				r.logger.Errorw("Failed to finalize Ionos user", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3User, err)
			}

			r.logger.Infow("Ionos user finalized", "name", req.Name, "namespace", req.Namespace, "userId", pendingUserId, "accessKey", accessKey)
			secret = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("%s-s3creds", s3User.Name),
					Namespace: s3User.Namespace,
				},
				StringData: map[string]string{
					secretDataKeyAccessKey:  accessKey,
					secretDataKeySecretKey:  secretKey,
					secretDataKeyIdentifier: pendingUserId,
				},
			}
			err = upsertSecret(ctx, r.Client, secret)
			if err != nil {
				r.logger.Errorw("Failed to upsert secret for S3User", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3User, err)
			}
			s3User.Status.SecretRef = secret.Name
			s3User.Status.UserIdentifier = pendingUserId
			s3User.Status.Created = true
			_ = r.Status().Update(ctx, s3User)
		} else if rustfsClient, ok := s3AdminClient.(*s3client.RustfsAdminClient); ok {
			identifier, accessKey, secretKey, err := rustfsClient.MakeUserWithCredentials(ctx, s3User.Name, userCreds.AccessKey, userCreds.SecretKey)
			if err != nil {
				r.logger.Errorw("Failed to create RustFS user", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3User, err)
			}
			r.logger.Infow("RustFS user created", "name", req.Name, "namespace", req.Namespace, "identifier", identifier, "accessKey", accessKey)
			userCreds.AccessKey = accessKey
			userCreds.SecretKey = secretKey
			userCreds.Identifier = identifier
			s3User.Status.Created = true
		} else {
			identifier, accessKey, secretKey, err := s3AdminClient.MakeUser(ctx, s3User.Name)
			if err != nil {
				r.logger.Errorw("Failed to create user", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3User, err)
			}
			r.logger.Infow("User created", "name", req.Name, "namespace", req.Namespace, "identifier", identifier, "accessKey", accessKey)
			secret = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("%s-s3creds", s3User.Name),
					Namespace: s3User.Namespace,
				},
				StringData: map[string]string{
					secretDataKeyAccessKey:  accessKey,
					secretDataKeySecretKey:  secretKey,
					secretDataKeyIdentifier: identifier,
				},
			}
			err = upsertSecret(ctx, r.Client, secret)
			if err != nil {
				r.logger.Errorw("Failed to upsert secret for S3User", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3User, err)
			}
			s3User.Status.SecretRef = secret.Name
			s3User.Status.UserIdentifier = identifier
			s3User.Status.ProviderMeta = identifier
			s3User.Status.Created = true
			_ = r.Status().Update(ctx, s3User)
			userCreds.AccessKey = accessKey
			userCreds.SecretKey = secretKey
			userCreds.Identifier = identifier
		}
	} else {
		r.logger.Debugw("User already exists", "name", req.Name, "namespace", req.Namespace)
		s3User.Status.LastAction = s3oditservicesv1alpha1.ActionUpdate
		err = r.Status().Update(ctx, s3User)
		if err != nil {
			r.logger.Errorw("Failed to update S3User resource status", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3User, err)
		}
	}

	// An in-flight rotation (pending* keys in the secret) is always driven to
	// completion, even if spec.rotationNonce was cleared or reset in the
	// meantime: the backend may already have switched, so converging the
	// secret is the only safe outcome. Clearing the nonce only prevents new
	// rotations; setting an older value re-triggers a rotation for it.
	rotationRequested := userExists && s3User.DeletionTimestamp == nil &&
		s3User.Spec.RotationNonce != "" && s3User.Spec.RotationNonce != s3User.Status.ObservedRotationNonce
	rotationPending := userExists && s3User.DeletionTimestamp == nil && secret != nil && hasPendingRotation(secret.Data)
	if rotationRequested || rotationPending {
		if secret == nil {
			r.logger.Errorw("Rotation requested but user secret is missing", "name", req.Name, "namespace", req.Namespace, "rotationNonce", s3User.Spec.RotationNonce)
			return r.HandleError(s3User, fmt.Errorf("rotation requested but user secret %q is missing", s3User.Status.SecretRef))
		}

		if err := r.reconcileCredentialRotation(ctx, s3User, s3AdminClient, &userCreds); err != nil {
			r.logger.Errorw("Failed to rotate user credentials", "name", req.Name, "namespace", req.Namespace, "error", err)
			return r.HandleError(s3User, err)
		}
	}

	// For Ionos servers, policies are created and managed by the S3Bucket controller
	// Skip policy processing for Ionos servers
	if s3AdminClient.GetType() == s3client.ServerTypeIonos {
		r.logger.Infow("Skipping policy processing for Ionos server", "name", req.Name, "namespace", req.Namespace)
	} else {
		for _, policyRef := range s3User.Spec.PolicyRefs {
			r.logger.Debugw("Applying policy to user", "name", req.Name, "namespace", req.Namespace, "policy", policyRef)

			policyCR := &s3oditservicesv1alpha1.S3Policy{}
			err := r.Get(ctx, client.ObjectKey{Namespace: req.Namespace, Name: policyRef}, policyCR)
			if err != nil {
				r.logger.Errorw("Failed to get S3Policy resource", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3User, err)
			}

			policyExists, err := s3AdminClient.PolicyExists(ctx, policyCR.Status.Name)
			if err != nil {
				r.logger.Errorw("Failed to check if policy exists", "name", req.Name, "namespace", req.Namespace, "error", err, "policy", policyRef, "realName", policyCR.Status.Name)
				return r.HandleError(s3User, err)
			}

			if !policyExists {
				r.logger.Errorw("Policy does not exist", "name", req.Name, "namespace", req.Namespace, "policy", policyRef, "realName", policyCR.Status.Name)
				return r.HandleError(s3User, fmt.Errorf("policy does not exist"))
			}

			err = s3AdminClient.ApplyPolicyToUser(ctx, policyCR.Status.Name, userCreds.AccessKey)
			if err != nil {
				r.logger.Errorw("Failed to apply policy to user", "name", req.Name, "namespace", req.Namespace, "error", err)
				return r.HandleError(s3User, err)
			}
			r.logger.Debugw("Policy applied to user", "name", req.Name, "namespace", req.Namespace, "policy", policyRef, "realName", policyCR.Status.Name)
		}
	}

	r.logger.Infow("Finished reconciling S3User", "name", req.Name, "namespace", req.Namespace)
	s3User.Status = s3oditservicesv1alpha1.S3UserStatus{
		CrStatus: s3oditservicesv1alpha1.CrStatus{
			State:             s3oditservicesv1alpha1.StateSuccess,
			LastAction:        s3User.Status.LastAction,
			LastMessage:       "S3User reconciled",
			LastReconcileTime: time.Now().Format(time.RFC3339),
			CurrentRetries:    0,
		},
		SecretRef:             s3User.Status.SecretRef,
		Created:               true,
		ProviderMeta:          s3User.Status.ProviderMeta,
		UserIdentifier:        s3User.Status.UserIdentifier,
		ObservedRotationNonce: s3User.Status.ObservedRotationNonce,
		LastRotatedAt:         s3User.Status.LastRotatedAt,
	}
	err = r.Status().Update(ctx, s3User)
	if err != nil {
		r.logger.Errorw("Failed to update S3User resource status", "name", req.Name, "namespace", req.Namespace, "error", err)
		return r.HandleError(s3User, err)
	}

	return ctrl.Result{
		RequeueAfter: 5 * time.Minute,
	}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *S3UserReconciler) SetupWithManager(mgr ctrl.Manager) error {
	logLevel := os.Getenv("LOG_LEVEL")
	if logLevel == "" {
		logLevel = LogLevelInfo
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
		For(&s3oditservicesv1alpha1.S3User{}).
		WithEventFilter(predicate.Or(predicate.GenerationChangedPredicate{}, predicate.LabelChangedPredicate{})).
		Complete(r)
}
