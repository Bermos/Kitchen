/*
Copyright 2026.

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
	"bytes"
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/provider/contract"
	"github.com/Bermos/Kitchen/internal/provider/naming"
	"github.com/Bermos/Kitchen/internal/provider/objectstore"
)

// The objectStore half of the ResourceClaim reconciler: a bucket from an
// objectStore-capable Connection, provisioned through
// internal/provider/objectstore — the MinIO the chart runs, or any
// S3-compatible store somebody else runs — with its binding written into a
// Secret in the application namespace and, since the provider declares
// previews get a fresh bucket, one bucket and one Secret per preview
// Environment.
//
// It is the third contract, and it is the first one's shape exactly: a
// Connection matched on a capability, a provisioner built from it, typed
// Requirements read off the claim's own slice of spec.config, three answers
// from the provider. The branch machinery is the postgres contract's,
// reached through claimBrancher, because a preview's own bucket and a
// preview's own database are the same thing to the reconciler — a
// provider-side resource created with the Environment and torn down with
// it, under either deletion policy.

// objectStoreContract is the claimContract for type objectStore.
type objectStoreContract struct{}

func (objectStoreContract) reconcile(
	ctx context.Context,
	r *ResourceClaimReconciler,
	claim *kitchenv1alpha1.ResourceClaim,
	project *kitchenv1alpha1.Project,
	conn *kitchenv1alpha1.Connection,
) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	provisioner, err := r.bucketProvisionerFor(ctx, conn)
	if err != nil {
		switch {
		case apierrors.IsNotFound(err):
			return r.pending(ctx, claim, "CredentialsMissing", err)
		case errors.Is(err, objectstore.ErrUnsupportedProvider):
			return r.failed(ctx, claim, "ProviderUnsupported", err)
		default:
			return r.failed(ctx, claim, "ProviderError", err)
		}
	}

	appNS := appNamespace(project.Name)
	if err := ensureNamespace(ctx, r.Client, appNS, project.Name); err != nil {
		return ctrl.Result{}, err
	}

	if result, done, err := r.provisionBucket(ctx, claim, provisioner, appNS); done {
		return result, err
	}

	claimType, _ := claim.Type()
	mode := declare(claim, claimType, conn.Spec.Provider)
	brancher := bucketBrancher{provisioner: provisioner, claim: claim.Name}
	branchErr := r.reconcileBranches(ctx, claim, project.Name, brancher, appNS,
		conn.Spec.Provider, mode.Isolated())
	stageErr := r.reconcileStages(ctx, claim, bucketStager(claim, provisioner), appNS, conn.Spec.Provider)

	// A binding is written once, when the bucket is provisioned, and what it
	// says about the *store* can change under it afterwards — which is
	// exactly what the bundled store gaining a certificate is (#382): the
	// same bucket at the same address, over https now, with a CA to verify
	// it against. An application left holding `http://` would be talking to
	// a store that no longer answers there, and nothing would say why.
	//
	// So the store's half of every binding is rewritten each pass, and only
	// that half: the credential is the bucket's, it is scoped to it, and
	// reissuing it to carry an address would roll every pod for a change
	// that is not theirs.
	if err := r.refreshBindingAddresses(ctx, provisioner, claim, appNS); err != nil {
		return ctrl.Result{}, err
	}

	reason := fmt.Sprintf("claim %s bound: %s via %s", claim.Name, claim.Spec.Type, conn.Name)
	if err := r.bind(ctx, claim, conn.Spec.Provider, reason, map[string]any{
		"type":           claim.Spec.Type,
		"connection":     conn.Name,
		"secret":         claim.Status.SecretName,
		"dataProvenance": claim.Status.DataProvenance,
		"residency":      claim.Status.Residency,
		"previewMode":    claim.Status.PreviewMode,
	}); err != nil {
		return ctrl.Result{}, err
	}
	if branchErr != nil || stageErr != nil {
		return ctrl.Result{RequeueAfter: claimRequeueDelay}, nil
	}
	log.Info("reconciled resource claim", "claim", claim.Name, "secret", claim.Status.SecretName)
	return ctrl.Result{}, nil
}

// finalize tears the preview buckets down under either policy, releases the
// Environments they held, and removes the claim's own bucket — with its
// objects and its credential — under deletionPolicy Delete alone. Retain
// leaves the bucket, its objects and its user at the store, and a claim of
// the same name created later against the same connection finds the bucket
// by name and re-issues the credential.
func (objectStoreContract) finalize(
	ctx context.Context,
	r *ResourceClaimReconciler,
	claim *kitchenv1alpha1.ResourceClaim,
) error {
	log := logf.FromContext(ctx)
	appNS := appNamespace(claim.Spec.ProjectRef.Name)

	provisioner, err := r.bucketProvisionerForClaim(ctx, claim)
	if err != nil {
		log.Info("finalizing claim without its provider", "claim", claim.Name, "reason", err.Error())
	}
	var brancher claimBrancher
	if provisioner != nil {
		brancher = bucketBrancher{provisioner: provisioner, claim: claim.Name}
	}

	for _, branch := range claim.Status.Branches {
		if err := r.deleteBranch(ctx, claim, brancher, appNS, branch); err != nil {
			return err
		}
	}
	if err := r.finalizeStages(ctx, claim, bucketStager(claim, provisioner), appNS); err != nil {
		return err
	}
	if err := r.releaseEnvironments(ctx, claim); err != nil {
		return err
	}

	if claim.Spec.DeletionPolicy == kitchenv1alpha1.ClaimDelete &&
		claim.Status.InstanceID != "" && provisioner != nil {
		if err := provisioner.Deprovision(ctx, claim.Status.InstanceID); err != nil {
			return err
		}
	}
	return nil
}

// provisionBucket creates the bucket and the shared binding Secret when
// either is missing.
//
// This is deliberately *not* the recomposition a database's binding gets
// (#398), and the difference is the credential: a store that mints one per
// bucket mints a **new** secret key every time it is asked, so asking on
// every pass would rotate the bucket's credential on every reconcile and roll
// every pod reading it, for ever. What can change under a bucket's binding
// without reissuing anything is the store's own half — where it answers, and
// what its certificate is verified against — and refreshBindingAddresses
// below writes exactly that over the binding each pass. So this binding is
// kept in step too; it is kept in step by the half that is safe to write.
func (r *ResourceClaimReconciler) provisionBucket(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	provisioner objectstore.Provisioner,
	appNS string,
) (ctrl.Result, bool, error) {
	secretName := claimSecretName(claim.Name)
	if claim.Status.InstanceID != "" {
		err := r.Get(ctx, types.NamespacedName{Namespace: appNS, Name: secretName}, &corev1.Secret{})
		if err == nil {
			return ctrl.Result{}, false, nil
		}
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, true, err
		}
		// The bucket exists and its Secret went missing: provisioning again
		// finds the bucket by name and re-issues its credential.
	}

	instance, err := provisionBucketInstance(ctx, claim, claimResource(claim), provisioner)
	switch {
	case errors.Is(err, objectstore.ErrNotReady):
		result, err := r.pending(ctx, claim, "Provisioning", err)
		return result, true, err
	case errors.Is(err, naming.ErrNotAdoptable):
		result, err := r.failed(ctx, claim, "InstanceNotAdoptable", err)
		return result, true, err
	case errors.Is(err, objectstore.ErrUnsatisfiable):
		result, err := r.failed(ctx, claim, "RequirementsUnsatisfiable", err)
		return result, true, err
	case err != nil:
		result, err := r.failed(ctx, claim, "ProvisionFailed", err)
		return result, true, err
	}
	if err := r.writeBindingSecret(ctx, claim, appNS, secretName,
		bucketBindingData(claim.Name, instance.Binding.Data())); err != nil {
		return ctrl.Result{}, true, err
	}
	claim.Status.InstanceID = instance.ID
	claim.Status.InstanceName = instance.Name
	claim.Status.SecretName = secretName
	claim.Status.DataProvenance = string(instance.Provenance)
	claim.Status.Residency = instance.Region
	setClaimCondition(claim, condProvisioned, metav1.ConditionTrue, "Provisioned",
		fmt.Sprintf("%s provisioned as %s", claim.Spec.Type, instance.ID))
	return ctrl.Result{}, false, nil
}

// provisionBucketInstance asks the provisioner for the claim's bucket, with
// the claim's requirements where the provisioner can take them, and refuses
// requirements it cannot rather than provisioning as though they had not
// been written down.
func provisionBucketInstance(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	resource naming.Resource,
	provisioner objectstore.Provisioner,
) (objectstore.Instance, error) {
	requirements := bucketRequirements(claim)
	if requirements.Empty() {
		return provisioner.Provision(ctx, resource)
	}
	capable, ok := provisioner.(objectstore.CapableProvisioner)
	if !ok {
		return objectstore.Instance{}, fmt.Errorf(
			"%w: this claim asks for versioning, public reads or a size, and connection %q cannot be asked "+
				"for any of them — drop config.objectStore from the claim",
			objectstore.ErrUnsatisfiable, claim.Connection())
	}
	return capable.ProvisionWith(ctx, resource, requirements)
}

// bucketRequirements reads the claim's spec.config into what the provisioner
// takes, keeping the CRD's vocabulary and the provider package's apart.
func bucketRequirements(claim *kitchenv1alpha1.ResourceClaim) objectstore.Requirements {
	cfg := claim.ObjectStore()
	return objectstore.Requirements{
		Versioning: cfg.Versioning,
		PublicRead: cfg.PublicRead,
		Size:       cfg.Size,
	}
}

// refreshBindingAddresses writes where the store is over every binding this
// claim owns — its own, each preview's and each stage's — leaving the credential and the
// bucket name alone.
//
// A provisioner that cannot say where its store is without asking it does
// nothing here; every one in this repository can, and the interface is what
// keeps this from knowing which it holds.
func (r *ResourceClaimReconciler) refreshBindingAddresses(
	ctx context.Context,
	provisioner objectstore.Provisioner,
	claim *kitchenv1alpha1.ResourceClaim,
	appNS string,
) error {
	addressable, ok := provisioner.(objectstore.Addressable)
	if !ok {
		return nil
	}
	where := addressable.Address()
	// The same two addresses as a fact on the claim, for the screen and for
	// `kitchen api`: the binding is a Secret nothing reads back, and which
	// address to presign against is the question this claim type asks.
	claim.Status.ObjectStore = &kitchenv1alpha1.ClaimObjectStoreStatus{
		Endpoint:       where.Endpoint,
		PublicEndpoint: where.PublicEndpoint,
		InCluster:      where.InCluster,
	}
	address := bucketBindingData(claim.Name, where.Data())

	names := []string{claim.Status.SecretName}
	for _, branch := range claim.Status.Branches {
		names = append(names, branch.SecretName)
	}
	for _, stage := range claim.Status.Stages {
		names = append(names, stage.SecretName)
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		secret := &corev1.Secret{}
		key := types.NamespacedName{Namespace: appNS, Name: name}
		if err := r.Get(ctx, key, secret); err != nil {
			if apierrors.IsNotFound(err) {
				// Provisioning writes it on the next pass; there is nothing
				// here to keep in step yet.
				continue
			}
			return err
		}
		changed := false
		for field, value := range address {
			switch {
			case len(value) == 0 && len(secret.Data[field]) > 0:
				// The store stopped serving a certificate the platform
				// issued. An application holding a CA that no longer signs
				// anything verifies against the wrong thing for ever.
				delete(secret.Data, field)
				changed = true
			case len(value) > 0 && !bytes.Equal(secret.Data[field], value):
				if secret.Data == nil {
					secret.Data = map[string][]byte{}
				}
				secret.Data[field] = value
				changed = true
			}
		}
		if !changed {
			continue
		}
		if err := r.Update(ctx, secret); err != nil {
			return err
		}
	}
	return nil
}

// bucketBrancher is an object store provisioner as reconcileBranches sees
// it: a preview's own bucket, created and torn down by name.
type bucketBrancher struct {
	provisioner objectstore.Provisioner
	// claim is whose bucket this is, which is what the certificate authority
	// half of a binding is addressed by — a preview's bucket is verified
	// against the same file at the same path as production's (#456).
	claim string
}

func (b bucketBrancher) createBranch(ctx context.Context, instanceID, name string) (claimBranchResult, error) {
	branch, err := b.provisioner.CreateBranch(ctx, instanceID, name)
	if err != nil {
		return claimBranchResult{}, err
	}
	return claimBranchResult{
		ID:         branch.ID,
		Provenance: string(branch.Provenance),
		Data:       bucketBindingData(b.claim, branch.Binding.Data()),
	}, nil
}

func (b bucketBrancher) deleteBranch(ctx context.Context, instanceID, branchID string) error {
	return b.provisioner.DeleteBranch(ctx, instanceID, branchID)
}

// idler is nil: a bucket is storage and no compute, so an idle preview's
// bucket already costs only what its objects cost. The claim's status says
// so in the provider's own words.
func (bucketBrancher) idler() claimIdler { return nil }

// bucketStager is an object store provisioner as the stage machinery sees it.
// A store mints a new credential each time it is asked for a bucket, so a
// stage's is asked for once and refreshBindingAddresses keeps the rest.
func bucketStager(claim *kitchenv1alpha1.ResourceClaim, provisioner objectstore.Provisioner) claimStager {
	if provisioner == nil {
		return claimStager{}
	}
	return claimStager{
		provision: func(
			ctx context.Context, _ *kitchenv1alpha1.Environment, res naming.Resource,
		) (claimStageResult, error) {
			instance, err := provisionBucketInstance(ctx, claim, res, provisioner)
			if err != nil {
				return claimStageResult{}, err
			}
			return claimStageResult{
				ID: instance.ID, Name: instance.Name, Residency: instance.Region,
				Data: bucketBindingData(claim.Name, instance.Binding.Data()),
			}, nil
		},
		deprovision: provisioner.Deprovision,
		reissues:    true,
	}
}

// bucketProvisionerFor builds the object store provisioner for a
// Connection, reading its access key pair from its credentials secret. The
// pair never appears in any status, log line or error this controller
// writes.
func (r *ResourceClaimReconciler) bucketProvisionerFor(
	ctx context.Context,
	conn *kitchenv1alpha1.Connection,
) (objectstore.Provisioner, error) {
	secretName := conn.Spec.CredentialsSecretRef.Name
	if secretName == "" {
		return nil, fmt.Errorf("connection %q names no credentials secret", conn.Name)
	}
	creds := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: conn.Namespace, Name: secretName}, creds); err != nil {
		return nil, err
	}
	accessKey := string(creds.Data[objectstore.CredentialKeyAccessKeyID])
	secretKey := string(creds.Data[objectstore.CredentialKeySecretAccessKey])
	if accessKey == "" || secretKey == "" {
		return nil, fmt.Errorf("credentials secret %q needs both %q and %q", secretName,
			objectstore.CredentialKeyAccessKeyID, objectstore.CredentialKeySecretAccessKey)
	}

	factory := r.Buckets
	if factory == nil {
		factory = objectstore.Default
	}
	return factory(objectstore.Options{Connection: conn, AccessKeyID: accessKey, SecretAccessKey: secretKey})
}

// bucketProvisionerForClaim resolves the claim's Connection first; used by
// finalization, where the Connection may already be gone.
func (r *ResourceClaimReconciler) bucketProvisionerForClaim(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
) (objectstore.Provisioner, error) {
	conn := &kitchenv1alpha1.Connection{}
	key := types.NamespacedName{Namespace: claim.Namespace, Name: claim.Connection()}
	if err := r.Get(ctx, key, conn); err != nil {
		return nil, err
	}
	return r.bucketProvisionerFor(ctx, conn)
}

// bucketBindingData adds the `caCertFile` key to a bucket binding: where the
// platform mounts the authority the `caCert` key beside it carries (#456).
//
// An S3 client is pointed at a certificate by a **file** — `AWS_CA_BUNDLE`,
// and every SDK's own spelling of it — so a binding that hands one over as a
// value leaves the application to write it to disk before anything can be
// verified. The Environment reconciler mounts it instead; this is the half
// that says where, and it is composed here rather than in the provider
// package because only the contract knows the claim's name.
//
// The key mirrors `caCert` exactly, absence included: a store with no private
// authority carries no path, and the address refresh — which writes `caCert`
// present-and-empty so that a store that *lost* one can say so — clears the
// path the same way.
func bucketBindingData(claimName string, data map[string][]byte) map[string][]byte {
	value, ok := data[objectstore.BindingKeyCACert]
	if !ok {
		return data
	}
	path := ""
	if len(value) > 0 {
		path = contract.CAFile(claimName)
	}
	data[objectstore.BindingKeyCACertFile] = []byte(path)
	return data
}
