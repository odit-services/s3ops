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
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	ctrl "sigs.k8s.io/controller-runtime"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"

	s3oditservicesv1alpha1 "github.com/odit-services/s3ops/api/v1alpha1"
	"github.com/odit-services/s3ops/internal/controller/mocks"
)

var _ = Describe("S3User Controller", Ordered, func() {
	ctx := context.Background()
	s3MockEnv := mocks.DefaultMockEnvs()
	s3MockSpy := mocks.S3ClientMockSpy{}
	var s3Server *s3oditservicesv1alpha1.S3Server
	var s3ServerBroken *s3oditservicesv1alpha1.S3Server
	var testReconciler *S3UserReconciler

	BeforeAll(func() {
		By("creating the test reconciler")
		testScheme := scheme.Scheme
		testScheme.AddKnownTypes(s3oditservicesv1alpha1.GroupVersion, &s3oditservicesv1alpha1.S3Server{})
		testScheme.AddKnownTypes(s3oditservicesv1alpha1.GroupVersion, &s3oditservicesv1alpha1.S3User{})
		testScheme.AddKnownTypes(s3oditservicesv1alpha1.GroupVersion, &s3oditservicesv1alpha1.S3Policy{})
		testReconciler = &S3UserReconciler{
			Client: k8sClient,
			Scheme: testScheme,
			logger: zap.NewNop().Sugar(),
			S3ClientFactory: &mocks.S3ClientFactoryMocked{
				S3ClientMockEnv: &s3MockEnv,
				S3ClientMockSpy: &s3MockSpy,
			},
		}
		serverReconciler := &S3ServerReconciler{
			Client: k8sClient,
			Scheme: testScheme,
			logger: zap.NewNop().Sugar(),
			S3ClientFactory: &mocks.S3ClientFactoryMocked{
				S3ClientMockEnv: &s3MockEnv,
				S3ClientMockSpy: &s3MockSpy,
			},
		}
		s3PolicyReconciler := &S3PolicyReconciler{
			Client: k8sClient,
			Scheme: testScheme,
			logger: zap.NewNop().Sugar(),
			S3ClientFactory: &mocks.S3ClientFactoryMocked{
				S3ClientMockEnv: &s3MockEnv,
				S3ClientMockSpy: &s3MockSpy,
			},
		}

		By("creating a test s3 server")
		s3Server = &s3oditservicesv1alpha1.S3Server{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-s3-server-user",
				Namespace: "default",
			},
			Spec: s3oditservicesv1alpha1.S3ServerSpec{
				Type:     "minio",
				Endpoint: s3MockEnv.ValidEndpoints[0],
				TLS:      true,
				Auth:     s3MockEnv.ValidCredentials[0],
			},
		}
		Expect(k8sClient.Create(ctx, s3Server)).To(Succeed())
		_, _ = serverReconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{
				Name:      s3Server.Name,
				Namespace: s3Server.Namespace,
			},
		})

		By("creating a invalid test s3 server")
		s3ServerBroken = &s3oditservicesv1alpha1.S3Server{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-s3-server-invalid-user",
				Namespace: "default",
			},
			Spec: s3oditservicesv1alpha1.S3ServerSpec{
				Type:     "minio",
				Endpoint: s3MockEnv.ValidEndpoints[0],
				TLS:      true,
				Auth: s3oditservicesv1alpha1.S3ServerAuthSpec{
					AccessKey: "invalid",
					SecretKey: "invalid",
				},
			},
		}
		Expect(k8sClient.Create(ctx, s3ServerBroken)).To(Succeed())
		_, _ = serverReconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{
				Name:      s3ServerBroken.Name,
				Namespace: s3ServerBroken.Namespace,
			},
		})

		By("creating a test s3 policy")
		s3Policy := &s3oditservicesv1alpha1.S3Policy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      s3MockEnv.ExistingPolicies[0],
				Namespace: "default",
			},
			Spec: s3oditservicesv1alpha1.S3PolicySpec{
				ServerRef: s3oditservicesv1alpha1.ServerReference{
					Name:      s3Server.Name,
					Namespace: s3Server.Namespace,
				},
				PolicyContent: s3MockEnv.ExistingPolicies[0],
			},
		}
		Expect(k8sClient.Create(ctx, s3Policy)).To(Succeed())
		_, _ = s3PolicyReconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{
				Name:      s3Policy.Name,
				Namespace: s3Policy.Namespace,
			},
		})
		Expect(k8sClient.Get(ctx, types.NamespacedName{
			Name:      s3Policy.Name,
			Namespace: s3Policy.Namespace,
		}, s3Policy)).To(Succeed())

		s3MockEnv.ExistingPolicies = append(s3MockEnv.ExistingPolicies, s3Policy.Status.Name)
	})
	Describe("Testing the reconcoile function", func() {
		Describe("Testing the reconciliation of a new s3user", func() {
			When("A new valid s3bucket is created with a valid s3server", func() {
				var err error
				var result ctrl.Result
				var s3User s3oditservicesv1alpha1.S3User
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					nameSpacedName := types.NamespacedName{
						Name:      "test-s3-user-nonexistent",
						Namespace: "default",
					}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
							PolicyRefs: []string{
								s3MockEnv.ExistingPolicies[0],
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())

					result, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("should return a result with requeue set higher than 0", func() {
					Expect(result.RequeueAfter).To(BeNumerically(">", 0))
				})
				It("should set the status state to success", func() {
					Expect(s3User.Status.State).To(Equal(s3oditservicesv1alpha1.StateSuccess))
				})
				It("should set the status last reconcile time", func() {
					Expect(s3User.Status.LastReconcileTime).ToNot(BeEmpty())
				})
				It("Should set the status created to true", func() {
					Expect(s3User.Status.Created).To(BeTrue())
				})
				It("Should set the status secret ref to a valid secret", func() {
					Expect(s3User.Status.SecretRef).ToNot(BeEmpty())
				})
				It("Should create a secret in the same namespace as the user", func() {
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
				})
				It("Should call the user exists function once", func() {
					Expect(s3MockSpy.UserExistsCalled).To(Equal(1))
				})
				It("Should call the make user function once", func() {
					Expect(s3MockSpy.MakeUserCalled).To(Equal(1))
				})
				It("Should call the policy exists function once for every referenced policy", func() {
					Expect(s3MockSpy.PolicyExistsCalled).To(Equal(len(s3User.Spec.PolicyRefs)))
				})
				It("Should call the assign policy function once for every referenced policy", func() {
					Expect(s3MockSpy.ApplyPolicyToUserCalled).To(Equal(len(s3User.Spec.PolicyRefs)))
				})
			})
			When("A new valid s3bucket is created with a invalid s3server", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					nameSpacedName := types.NamespacedName{
						Name:      "test-s3-user-invalid",
						Namespace: "default",
					}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3ServerBroken.Name,
								Namespace: s3ServerBroken.Namespace,
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())

					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should return an error", func() {
					Expect(err).To(HaveOccurred())
				})
				It("should set the status state to success", func() {
					Expect(s3User.Status.State).To(Equal(s3oditservicesv1alpha1.StateFailed))
				})
				It("should set the status last reconcile time", func() {
					Expect(s3User.Status.LastReconcileTime).ToNot(BeEmpty())
				})
				It("should not set the created status to true", func() {
					Expect(s3User.Status.Created).ToNot(BeTrue())
				})
				It("should never call the user exists function", func() {
					Expect(s3MockSpy.UserExistsCalled).To(Equal(0))
				})
				It("should never call the make user function", func() {
					Expect(s3MockSpy.MakeUserCalled).To(Equal(0))
				})
			})
		})
		Describe("Testing the reconciliation of a existing s3user", func() {
			When("A valid s3 user get's updated without any changes", func() {
				var err error
				var result ctrl.Result
				var s3User s3oditservicesv1alpha1.S3User
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					nameSpacedName := types.NamespacedName{
						Name:      "test-s3-user-update-nochanges",
						Namespace: "default",
					}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())

					result, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())

					s3MockSpy = mocks.S3ClientMockSpy{}
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))

					result, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("should return a result with requeue set higher than 0", func() {
					Expect(result.RequeueAfter).To(BeNumerically(">", 0))
				})
				It("should set the status state to success", func() {
					Expect(s3User.Status.State).To(Equal(s3oditservicesv1alpha1.StateSuccess))
				})
				It("should set the status last reconcile time", func() {
					Expect(s3User.Status.LastReconcileTime).ToNot(BeEmpty())
				})
				It("Should set the status secret ref to a valid secret", func() {
					Expect(s3User.Status.SecretRef).ToNot(BeEmpty())
				})
				It("Should create a secret in the same namespace as the user", func() {
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
				})
				It("Should call the user exists function once", func() {
					Expect(s3MockSpy.UserExistsCalled).To(Equal(1))
				})
				It("Should never call the make user function", func() {
					Expect(s3MockSpy.MakeUserCalled).To(Equal(0))
				})
			})
		})
		Describe("Testing the reconciliation of a deleted s3user", func() {
			When("A valid s3 user gets deleted", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					nameSpacedName := types.NamespacedName{
						Name:      "test-s3-user-delete",
						Namespace: "default",
					}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())

					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))
					s3MockSpy = mocks.S3ClientMockSpy{}
					Expect(k8sClient.Delete(ctx, &s3User)).To(Succeed())
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("should have deleted the s3user resource", func() {
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Name,
						Namespace: s3User.Namespace,
					}, &s3User)).ToNot(Succeed())
				})
				It("should have deleted the secret", func() {
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).ToNot(Succeed())
				})
				It("Should call the user exists function once", func() {
					Expect(s3MockSpy.UserExistsCalled).To(Equal(1))
				})
				It("Should call the remove user function once", func() {
					Expect(s3MockSpy.RemoveUserCalled).To(Equal(1))
				})
			})
		})
		Describe("Testing credential rotation", func() {
			When("rotationNonce is set on an existing s3user", func() {
				var err error
				var result ctrl.Result
				var s3User s3oditservicesv1alpha1.S3User
				var initialSecretKey string
				var rotatedSecret *corev1.Secret
				nameSpacedName := types.NamespacedName{
					Name:      "test-s3-user-rotate",
					Namespace: "default",
				}
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())

					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					initialSecretKey = string(secret.Data["secretKey"])
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))

					s3MockSpy = mocks.S3ClientMockSpy{}
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
					s3User.Spec.RotationNonce = "rotate-1"
					Expect(k8sClient.Update(ctx, &s3User)).To(Succeed())

					result, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
					rotatedSecret = &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, rotatedSecret)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("should return a result with requeue set higher than 0", func() {
					Expect(result.RequeueAfter).To(BeNumerically(">", 0))
				})
				It("should set the last action to ROTATE", func() {
					Expect(s3User.Status.LastAction).To(Equal(s3oditservicesv1alpha1.ActionRotate))
				})
				It("should record the observed rotation nonce", func() {
					Expect(s3User.Status.ObservedRotationNonce).To(Equal("rotate-1"))
				})
				It("should record the rotation timestamp", func() {
					Expect(s3User.Status.LastRotatedAt).ToNot(BeNil())
				})
				It("should change the secret key in the user secret", func() {
					Expect(string(rotatedSecret.Data["secretKey"])).ToNot(BeEmpty())
					Expect(string(rotatedSecret.Data["secretKey"])).ToNot(Equal(initialSecretKey))
				})
				It("should record the applied nonce and old key in the secret and clear pending keys", func() {
					Expect(string(rotatedSecret.Data["appliedRotationNonce"])).To(Equal("rotate-1"))
					Expect(string(rotatedSecret.Data["appliedOldAccessKey"])).To(Equal("test-s3-user-rotate"))
					Expect(rotatedSecret.Data).ToNot(HaveKey("pendingAccessKey"))
					Expect(rotatedSecret.Data).ToNot(HaveKey("pendingSecretKey"))
					Expect(rotatedSecret.Data).ToNot(HaveKey("pendingRotationNonce"))
					Expect(rotatedSecret.Data).ToNot(HaveKey("pendingOldAccessKey"))
					Expect(rotatedSecret.Data).ToNot(HaveKey("provisioningRotationNonce"))
				})
				It("Should provision, activate and revoke exactly once", func() {
					Expect(s3MockSpy.ProvisionCalled).To(Equal(1))
					Expect(s3MockSpy.ActivateCalled).To(Equal(1))
					Expect(s3MockSpy.RevokeCalled).To(Equal(1))
				})
				It("Should never call the make user function for rotation", func() {
					Expect(s3MockSpy.MakeUserCalled).To(Equal(0))
				})
			})

			When("the same rotationNonce is reconciled again", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					nameSpacedName := types.NamespacedName{
						Name:      "test-s3-user-rotate",
						Namespace: "default",
					}
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("Should not rotate credentials again", func() {
					Expect(s3MockSpy.ProvisionCalled).To(Equal(0))
					Expect(s3MockSpy.ActivateCalled).To(Equal(0))
					Expect(s3MockSpy.RevokeCalled).To(Equal(0))
				})
				It("should keep the observed rotation nonce", func() {
					Expect(s3User.Status.ObservedRotationNonce).To(Equal("rotate-1"))
				})
			})

			When("pending credentials for the nonce already exist", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				nameSpacedName := types.NamespacedName{
					Name:      "test-s3-user-rotate-resume",
					Namespace: "default",
				}
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))

					// Simulate a crash between provisioning and activation: the
					// pending credentials are persisted, the backend switch
					// has not happened yet.
					secret.Data["pendingAccessKey"] = []byte("pending-ak")
					secret.Data["pendingSecretKey"] = []byte("pending-sk")
					secret.Data["pendingRotationNonce"] = []byte("rotate-resume")
					Expect(k8sClient.Update(ctx, secret)).To(Succeed())

					s3MockSpy = mocks.S3ClientMockSpy{}
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
					s3User.Spec.RotationNonce = "rotate-resume"
					Expect(k8sClient.Update(ctx, &s3User)).To(Succeed())

					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("Should resume without provisioning again", func() {
					Expect(s3MockSpy.ProvisionCalled).To(Equal(0))
					Expect(s3MockSpy.ActivateCalled).To(Equal(1))
					Expect(s3MockSpy.RevokeCalled).To(Equal(1))
				})
				It("should commit the pending credentials and record the nonce", func() {
					Expect(s3User.Status.ObservedRotationNonce).To(Equal("rotate-resume"))
					Expect(s3User.Status.LastRotatedAt).ToNot(BeNil())
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					Expect(string(secret.Data["accessKey"])).To(Equal("pending-ak"))
					Expect(string(secret.Data["secretKey"])).To(Equal("pending-sk"))
					Expect(secret.Data).ToNot(HaveKey("pendingRotationNonce"))
				})
			})

			When("the rotation already happened but the status update was lost", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				nameSpacedName := types.NamespacedName{
					Name:      "test-s3-user-rotate-repair",
					Namespace: "default",
				}
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))

					// Simulate a crash after the commit: active credentials
					// and the applied record are persisted, but the status
					// still shows no rotation.
					secret.Data["accessKey"] = []byte("repaired-ak")
					secret.Data["secretKey"] = []byte("repaired-sk")
					secret.Data["appliedRotationNonce"] = []byte("rotate-repair")
					secret.Data["appliedRotatedAt"] = []byte("2026-12-08T13:00:00Z")
					Expect(k8sClient.Update(ctx, secret)).To(Succeed())

					s3MockSpy = mocks.S3ClientMockSpy{}
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
					s3User.Spec.RotationNonce = "rotate-repair"
					Expect(k8sClient.Update(ctx, &s3User)).To(Succeed())

					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("Should not touch the backend at all", func() {
					Expect(s3MockSpy.ProvisionCalled).To(Equal(0))
					Expect(s3MockSpy.ActivateCalled).To(Equal(0))
					Expect(s3MockSpy.RevokeCalled).To(Equal(0))
				})
				It("should repair the status from the secret", func() {
					Expect(s3User.Status.ObservedRotationNonce).To(Equal("rotate-repair"))
					Expect(s3User.Status.LastRotatedAt).ToNot(BeNil())
					Expect(s3User.Status.LastRotatedAt.Time.UTC().Format(time.RFC3339)).To(Equal("2026-12-08T13:00:00Z"))
				})
				It("should leave the committed credentials untouched", func() {
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					Expect(string(secret.Data["accessKey"])).To(Equal("repaired-ak"))
					Expect(string(secret.Data["secretKey"])).To(Equal("repaired-sk"))
				})
			})

			When("rotationNonce is already set when the user is created", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				nameSpacedName := types.NamespacedName{
					Name:      "test-s3-user-rotate-at-create",
					Namespace: "default",
				}
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
							RotationNonce: "rotate-at-create",
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("Should create the user without rotating the fresh credentials", func() {
					Expect(s3MockSpy.MakeUserCalled).To(Equal(1))
					Expect(s3MockSpy.ProvisionCalled).To(Equal(0))
					Expect(s3User.Status.ObservedRotationNonce).To(BeEmpty())
				})
				It("Should rotate on the next reconcile once the user exists", func() {
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))

					s3MockSpy = mocks.S3ClientMockSpy{}
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
					Expect(s3MockSpy.ProvisionCalled).To(Equal(1))
					Expect(s3User.Status.ObservedRotationNonce).To(Equal("rotate-at-create"))
				})
			})

			When("the backend switch committed but revocation was interrupted", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				nameSpacedName := types.NamespacedName{
					Name:      "test-s3-user-rotate-crash",
					Namespace: "default",
				}
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))

					// Simulate a crash between commit and revoke: the active
					// keys are already the new ones, pending is kept, the
					// old key was never revoked.
					secret.Data["accessKey"] = []byte("committed-ak")
					secret.Data["secretKey"] = []byte("committed-sk")
					secret.Data["appliedRotationNonce"] = []byte("rotate-crash")
					secret.Data["appliedRotatedAt"] = []byte("2026-12-08T13:00:00Z")
					secret.Data["appliedOldAccessKey"] = []byte("orig-ak")
					secret.Data["pendingAccessKey"] = []byte("committed-ak")
					secret.Data["pendingSecretKey"] = []byte("committed-sk")
					secret.Data["pendingRotationNonce"] = []byte("rotate-crash")
					secret.Data["pendingOldAccessKey"] = []byte("orig-ak")
					Expect(k8sClient.Update(ctx, secret)).To(Succeed())

					s3MockSpy = mocks.S3ClientMockSpy{}
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
					s3User.Spec.RotationNonce = "rotate-crash"
					Expect(k8sClient.Update(ctx, &s3User)).To(Succeed())

					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("Should revoke the persisted old key, not the active one", func() {
					Expect(s3MockSpy.ProvisionCalled).To(Equal(0))
					Expect(s3MockSpy.ActivateCalled).To(Equal(0))
					Expect(s3MockSpy.RevokeCalled).To(Equal(1))
					Expect(s3MockSpy.LastRevokeOldAccessKey).To(Equal("orig-ak"))
					Expect(s3MockSpy.LastRevokeNewAccessKey).To(Equal("committed-ak"))
				})
				It("should finalize the rotation", func() {
					Expect(s3User.Status.ObservedRotationNonce).To(Equal("rotate-crash"))
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					Expect(string(secret.Data["accessKey"])).To(Equal("committed-ak"))
					Expect(secret.Data).ToNot(HaveKey("pendingRotationNonce"))
				})
			})

			When("revoking the old credentials fails", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				nameSpacedName := types.NamespacedName{
					Name:      "test-s3-user-rotate-revkfail",
					Namespace: "default",
				}
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
							RotationNonce: "rotate-revkfail",
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))

					s3MockSpy = mocks.S3ClientMockSpy{RevokeErr: errors.New("revoke boom")}
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should return an error", func() {
					Expect(err).To(HaveOccurred())
				})
				It("should keep pending credentials and the committed switch", func() {
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					Expect(string(secret.Data["pendingRotationNonce"])).To(Equal("rotate-revkfail"))
					Expect(string(secret.Data["appliedRotationNonce"])).To(Equal("rotate-revkfail"))
					Expect(string(secret.Data["secretKey"])).To(Equal("mocked-rotated-secret-key"))
					Expect(s3User.Status.ObservedRotationNonce).To(BeEmpty())
				})
				It("Should resume at revocation without provisioning again", func() {
					s3MockSpy.RevokeErr = nil
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
					Expect(s3MockSpy.ProvisionCalled).To(Equal(1))
					Expect(s3MockSpy.RevokeCalled).To(Equal(2))
					Expect(s3User.Status.ObservedRotationNonce).To(Equal("rotate-revkfail"))
				})
			})

			When("a stale pending rotation exists and a new nonce is requested", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				nameSpacedName := types.NamespacedName{
					Name:      "test-s3-user-rotate-stale",
					Namespace: "default",
				}
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))

					// Stale pending from an older, never-finished rotation.
					secret.Data["pendingAccessKey"] = []byte("stale-ak")
					secret.Data["pendingSecretKey"] = []byte("stale-sk")
					secret.Data["pendingRotationNonce"] = []byte("stale-nonce")
					Expect(k8sClient.Update(ctx, secret)).To(Succeed())

					s3MockSpy = mocks.S3ClientMockSpy{}
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
					s3User.Spec.RotationNonce = "fresh-nonce"
					Expect(k8sClient.Update(ctx, &s3User)).To(Succeed())

					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("Should complete the stale rotation first without provisioning", func() {
					Expect(s3MockSpy.ProvisionCalled).To(Equal(0))
					Expect(s3User.Status.ObservedRotationNonce).To(Equal("stale-nonce"))
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					Expect(string(secret.Data["accessKey"])).To(Equal("stale-ak"))
				})
			})

			When("the nonce is cleared while a rotation is pending", func() {
				var err error
				var s3User s3oditservicesv1alpha1.S3User
				nameSpacedName := types.NamespacedName{
					Name:      "test-s3-user-rotate-clear",
					Namespace: "default",
				}
				BeforeAll(func() {
					s3MockSpy = mocks.S3ClientMockSpy{}
					s3User = s3oditservicesv1alpha1.S3User{
						ObjectMeta: metav1.ObjectMeta{
							Name:      nameSpacedName.Name,
							Namespace: nameSpacedName.Namespace,
						},
						Spec: s3oditservicesv1alpha1.S3UserSpec{
							ServerRef: s3oditservicesv1alpha1.ServerReference{
								Name:      s3Server.Name,
								Namespace: s3Server.Namespace,
							},
						},
					}
					Expect(k8sClient.Create(ctx, &s3User)).To(Succeed())
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(err).ToNot(HaveOccurred())
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, types.NamespacedName{
						Name:      s3User.Status.SecretRef,
						Namespace: s3User.Namespace,
					}, secret)).To(Succeed())
					s3MockEnv.ExistingUsers = append(s3MockEnv.ExistingUsers, string(secret.Data["accessKey"]))

					secret.Data["pendingAccessKey"] = []byte("pending-ak")
					secret.Data["pendingSecretKey"] = []byte("pending-sk")
					secret.Data["pendingRotationNonce"] = []byte("pending-nonce")
					Expect(k8sClient.Update(ctx, secret)).To(Succeed())

					// The nonce stays empty: the pending transaction must
					// still be completed, never rolled back silently.
					s3MockSpy = mocks.S3ClientMockSpy{}
					_, err = testReconciler.Reconcile(ctx, ctrl.Request{
						NamespacedName: nameSpacedName,
					})
					Expect(k8sClient.Get(ctx, nameSpacedName, &s3User)).To(Succeed())
				})

				It("Should not return an error", func() {
					Expect(err).ToNot(HaveOccurred())
				})
				It("Should complete the pending rotation", func() {
					Expect(s3MockSpy.ProvisionCalled).To(Equal(0))
					Expect(s3MockSpy.ActivateCalled).To(Equal(1))
					Expect(s3User.Status.ObservedRotationNonce).To(Equal("pending-nonce"))
				})
			})
		})
	})
})
