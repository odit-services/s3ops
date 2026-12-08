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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// S3UserSpec defines the desired state of S3User
type S3UserSpec struct {
	// +kubebuilder:validation:Required
	ServerRef ServerReference `json:"serverRef" yaml:"serverRef"`

	// +Optional
	// +kubebuilder:validation:Optional
	// +kubebuilder:default={}
	PolicyRefs []string `json:"policyRefs" yaml:"policyRefs"`

	// +Optional
	// +kubebuilder:validation:Optional
	// RotationNonce triggers a credential rotation when set to a non-empty
	// value that differs from status.observedRotationNonce.
	// Set it to a new value (e.g. a timestamp) to rotate the accessKey/secretKey
	// stored in the user secret. The operator updates the secret in place and
	// records the nonce in status.observedRotationNonce on success.
	// An empty value never triggers a rotation. If set on a brand-new user,
	// the rotation runs on a subsequent reconcile once the user exists.
	// Clearing the nonce prevents new rotations, but an in-flight rotation
	// still completes: the backend may already have switched, so converging
	// the secret is the only safe outcome. Setting an older value triggers
	// a rotation for that value again.
	RotationNonce string `json:"rotationNonce,omitempty" yaml:"rotationNonce,omitempty"`
}

// S3UserStatus defines the observed state of S3User
type S3UserStatus struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file
	CrStatus              `json:",inline" yaml:",inline"`
	Created               bool         `json:"created,omitempty"`
	SecretRef             string       `json:"secretRef,omitempty"`
	ProviderMeta          string       `json:"providerMeta,omitempty" yaml:"providerMeta,omitempty"` // This can be used to store provider-specific metadata, like user ID or ARN
	UserIdentifier        string       `json:"userIdentifier,omitempty"`                             // This can be used to store a unique identifier for the user, like an email or username
	ObservedRotationNonce string       `json:"observedRotationNonce,omitempty"`
	LastRotatedAt         *metav1.Time `json:"lastRotatedAt,omitempty"`
}

// +kubebuilder:webhook:path=/validate-s3-odit-services-v1alpha1-s3user,mutating=false,failurePolicy=fail,sideEffects=None,groups=s3.odit.services,resources=s3users,verbs=create;update,versions=v1alpha1,name=vs3user.s3.odit.services,admissionReviewVersions=v1

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Created",type="boolean",JSONPath=".status.created",description="Whether the resource has been created"
// +kubebuilder:printcolumn:name="State",type="string",JSONPath=".status.state",description="The current state of the resource"
// +kubebuilder:printcolumn:name="LastAction",type="string",JSONPath=".status.lastAction",description="The last action taken on the resource"

// S3User is the Schema for the s3users API
type S3User struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   S3UserSpec   `json:"spec,omitempty"`
	Status S3UserStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// S3UserList contains a list of S3User
type S3UserList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []S3User `json:"items"`
}
