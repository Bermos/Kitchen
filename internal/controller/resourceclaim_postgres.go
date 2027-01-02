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
	"context"
	"errors"
	"fmt"
	"net/url"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/provider/cache"
	"github.com/Bermos/Kitchen/internal/provider/contract"
	"github.com/Bermos/Kitchen/internal/provider/database"
	"github.com/Bermos/Kitchen/internal/provider/inngest"
	"github.com/Bermos/Kitchen/internal/provider/naming"
	"github.com/Bermos/Kitchen/internal/provider/objectstore"
)

// The postgres half of the ResourceClaim reconciler: a database from a
// database-capable Connection, provisioned through internal/provider/database
// — Neon, or CloudNativePG in this cluster — with its binding written into a
// Secret in the application namespace and, where the provider gives previews
// a database of their own, one branch and one Secret per preview Environment.
//
// It is the first contract and the one the others are shaped after: a
// Connection matched on a capability, a provisioner built from it, a typed
// Requirements read off the claim's own slice of spec.config, and three
// answers from the provider — bound, not ready yet, or refused with a
// message.

const (
	// claimBranchFinalizer is this controller's hold on a preview Environment
	// it created a database branch for. The Environment's own reconciler
	// knows nothing about branches: the claim controller watches Environments,
	// tears the branch and its Secret down when one is deleted, and only then
	// releases this finalizer — the whole branch relationship stays in one
	// controller.
	claimBranchFinalizer = "kitchen.bermos.dev/resourceclaim-branch"

	// databaseTokenKey is the key in a database Connection's credentials
	// secret holding the provider API token.
	databaseTokenKey = "token"

	condBranchesReady = "PreviewBranchesReady"

	// condServerCertificate says which authority signed the database this
	// claim binds, so that "one CA, and inject it" is a fact an operator can
	// read off the claim rather than one they have to go and check a Cluster
	// for (#443, #468 step 5a).
	//
	// True means the platform's own internal CA — the same root that signs
	// the telemetry store, the identity provider's database and the object
	// store — so a workload trusting one authority trusts everything Kitchen
	// runs. False is not a fault and is classified as such: the connection is
	// still `verify-full` against a certificate the binding carries, and what
	// differs is only who vouches for it.
	condServerCertificate = "ServerCertificate"
)

// ConditionServerCertificate and the two reasons it carries are exported
// because the API classifies them; see internal/api/conditions.go.
const (
	// ConditionServerCertificate is condServerCertificate, for that table.
	ConditionServerCertificate = condServerCertificate
	// ReasonPlatformCA is a database on the platform's own internal CA.
	ReasonPlatformCA = "PlatformCA"
	// ReasonProviderCA is one on an authority its own operator generated,
	// which is where an installation with no platform CA — no cert-manager,
	// or one that has not issued yet — stays.
	ReasonProviderCA = "ProviderCA"
)

// The self-hosted database provider: CloudNativePG's Clusters are what a
// postgres claim becomes in this cluster, and the pod and node reads are how
// the claim's residency is *reported* — the node its primary landed on is
// where the data actually is.
// +kubebuilder:rbac:groups=postgresql.cnpg.io,resources=clusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch

// postgresContract is the claimContract for type postgres.
type postgresContract struct{}

// reconcile provisions the database through the Connection's plugin, keeps
// the preview branches in step, and binds.
func (postgresContract) reconcile(
	ctx context.Context,
	r *ResourceClaimReconciler,
	claim *kitchenv1alpha1.ResourceClaim,
	project *kitchenv1alpha1.Project,
	conn *kitchenv1alpha1.Connection,
) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	provisioner, err := r.provisionerFor(ctx, conn)
	if err != nil {
		switch {
		case apierrors.IsNotFound(err):
			return r.pending(ctx, claim, "CredentialsMissing", err)
		case errors.Is(err, database.ErrUnsupportedProvider):
			return r.failed(ctx, claim, "ProviderUnsupported", err)
		default:
			return r.failed(ctx, claim, "ProviderError", err)
		}
	}

	// The binding Secret lives in the application namespace; a claim can be
	// bound before the project's first build creates it.
	appNS := appNamespace(project.Name)
	if err := ensureNamespace(ctx, r.Client, appNS, project.Name); err != nil {
		return ctrl.Result{}, err
	}

	if result, done, err := r.provision(ctx, claim, provisioner, appNS); done {
		return result, err
	}

	// What is keeping this database's data, and what the destination can
	// reconstruct it to (#245 phase 2). It runs against the claim's own
	// instance and never against a branch, which is the whole of "previews
	// default off": a preview's database is fresh and empty, and archiving
	// one is pure cost.
	backupErr := r.reconcileClaimBackup(ctx, claim, provisioner, conn)

	claimType, _ := claim.Type()
	mode := declare(claim, claimType, conn.Spec.Provider)
	brancher := databaseBrancher{provisioner: provisioner, claim: claim.Name}
	branchErr := r.reconcileBranches(ctx, claim, project.Name, brancher, appNS,
		conn.Spec.Provider, mode.Isolated())
	stageErr := r.reconcileStages(ctx, claim, databaseStager(claim, provisioner), appNS, conn.Spec.Provider)

	// What this database can be recovered to, and what has been. It runs
	// after the shared binding exists and before the bind below writes the
	// status, because promoting a recovery *is* a rewrite of that binding.
	recoveryErr := r.reconcileRecoveries(ctx, claim, provisioner, appNS, conn.Spec.Provider)

	// The declaration travels in the bind's audit record: what the data
	// derives from and where the provider put it are the two facts the
	// binding is answerable for. "" reads as undeclared/unreported — the
	// record states the absence rather than omitting it.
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
	if branchErr != nil || stageErr != nil || recoveryErr != nil || backupErr != nil {
		// The shared binding works either way; the branch, recovery and
		// backup status carry the provider's complaint and the requeue
		// retries it. A backup that could not be configured is emphatically
		// not a claim that failed — the application is reading its database
		// throughout — so it moves the requeue and nothing else.
		if backupErr != nil {
			log.Info("could not keep the claim's backup policy in force",
				"claim", claim.Name, "reason", backupErr.Error())
		}
		return ctrl.Result{RequeueAfter: claimRequeueDelay}, nil
	}
	log.Info("reconciled resource claim", "claim", claim.Name, "secret", claim.Status.SecretName)
	return ctrl.Result{}, nil
}

// finalize tears the branches down, releases the Environments they held, and
// deprovisions the database — the last only under deletionPolicy Delete:
// Retain is the default precisely so that deleting the claim in front of a
// production database cannot destroy its data.
func (postgresContract) finalize(
	ctx context.Context,
	r *ResourceClaimReconciler,
	claim *kitchenv1alpha1.ResourceClaim,
) error {
	log := logf.FromContext(ctx)
	appNS := appNamespace(claim.Spec.ProjectRef.Name)

	// Best-effort: with the Connection or its credentials already gone there
	// is no provider to talk to, and blocking deletion on one would wedge the
	// claim (and any project teardown behind it) forever. Provider *errors*
	// below do return and retry — an unreachable API is transient, a deleted
	// Connection is not.
	provisioner, err := r.provisionerForClaim(ctx, claim)
	if err != nil {
		log.Info("finalizing claim without its provider", "claim", claim.Name, "reason", err.Error())
	}
	var brancher claimBrancher
	if provisioner != nil {
		brancher = databaseBrancher{provisioner: provisioner, claim: claim.Name}
	}

	for _, branch := range claim.Status.Branches {
		if err := r.deleteBranch(ctx, claim, brancher, appNS, branch); err != nil {
			return err
		}
	}
	if err := r.finalizeStages(ctx, claim, databaseStager(claim, provisioner), appNS); err != nil {
		return err
	}
	if provisioner != nil {
		if err := r.finalizeRecoveries(ctx, claim, provisioner, appNS); err != nil {
			return err
		}
	}
	if err := r.releaseEnvironments(ctx, claim); err != nil {
		return err
	}
	// The credential copies the backup policy needed, and nothing at the
	// destination: backups outlive the claim under either deletion policy,
	// pruned by their own retention and by nothing else.
	if err := r.finalizeClaimBackup(ctx, claim); err != nil {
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

// provision creates the provider-side instance, recomposes the shared
// binding, and writes it whenever it differs from the one that is there.
// done=true means the caller returns result and err as they are —
// provisioning failed and status already says why.
//
// **A binding is reconciled, not written once** (#398). This used to return
// the moment the instance and its Secret both existed, so a binding was
// composed at first provision and never again: every change to what a binding
// holds reached the claims made after it and no claim made before it, in
// silence. #379's `sslmode=require` is the one that made it visible — the
// installations carrying the most data were exactly the ones it passed over —
// and the `ca` key beside it would have inherited the same hole. So the
// provisioner is asked on every pass, which it is built for (Provision is
// idempotent by name and finds what is there), and writeBindingSecret writes
// only a difference. A binding that does change rolls the workloads reading
// it, with the reason in the activity feed (#277).
//
// **A claim that is already bound never loses its binding to a recomposition
// that fails.** A provider restarting, an image that stopped satisfying the
// claim, an API that cannot be reached: none of them un-make the database the
// application is reading, so the binding already written stands and the next
// pass tries again. Only a claim with nothing yet takes the Pending and
// Failed transitions below.
func (r *ResourceClaimReconciler) provision(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	provisioner database.Provisioner,
	appNS string,
) (ctrl.Result, bool, error) {
	secretName := claimSecretName(claim.Name)
	bound, err := r.hasBinding(ctx, claim, appNS, secretName)
	if err != nil {
		return ctrl.Result{}, true, err
	}

	instance, err := provisionInstance(ctx, claim, claimResource(claim), provisioner)
	if err != nil && bound {
		// The requeue is what makes the refresh happen without anybody
		// nudging it: a database that was restarting when the operator came
		// up must not keep a binding composed by an older release until the
		// next unrelated event.
		logf.FromContext(ctx).Info("keeping the binding this claim already has",
			"claim", claim.Name, "reason", err.Error())
		return ctrl.Result{RequeueAfter: claimRequeueDelay}, true, nil
	}
	switch {
	case errors.Is(err, database.ErrNotReady):
		// The database exists and is coming up. That is Pending and not
		// Failed: a database the platform runs itself takes minutes, and a
		// claim that read Failed for every one of them would teach everybody
		// to ignore the word.
		result, err := r.pending(ctx, claim, "Provisioning", err)
		return result, true, err
	case errors.Is(err, naming.ErrNotAdoptable):
		// Somebody else's data, or data whose owner nothing records. The
		// claim fails with the provider's own sentence on its condition
		// rather than binding to it, and the requeue picks it up once an
		// operator has acted.
		result, err := r.failed(ctx, claim, "InstanceNotAdoptable", err)
		return result, true, err
	case errors.Is(err, database.ErrUnsatisfiable):
		// The claim asked for something no image can supply. Nothing was
		// created and retrying will refuse again, so the message is the whole
		// answer — which is the point of asking for capabilities on the claim
		// rather than discovering them in a crash loop.
		result, err := r.failed(ctx, claim, "RequirementsUnsatisfiable", err)
		return result, true, err
	case err != nil:
		result, err := r.failed(ctx, claim, "ProvisionFailed", err)
		return result, true, err
	}
	// A promoted recovery owns this claim's binding: promoteRecovery writes
	// the recovery's binding over it on every pass, so writing the instance's
	// own here would be two reconcilers taking turns and every environment
	// rolling between two databases for as long as both ran.
	if claim.Spec.PromotedRecovery == "" {
		if err := r.writeBindingSecret(ctx, claim, appNS, secretName,
			databaseBindingData(claim.Name, instance.Binding)); err != nil {
			return ctrl.Result{}, true, err
		}
	}
	claim.Status.InstanceID = instance.ID
	claim.Status.InstanceName = instance.Name
	claim.Status.SecretName = secretName
	// The provider's own account of what it handed over, and where it put
	// it. Both may be empty — an undeclared provenance and an unreported
	// placement are states the status carries as absences, and the policy
	// engine and the inventory read them as such rather than guessing.
	claim.Status.DataProvenance = string(instance.Provenance)
	claim.Status.Residency = instance.Region
	setServerCertificateCondition(claim, instance.CertificateAuthority)
	setClaimCondition(claim, condProvisioned, metav1.ConditionTrue, "Provisioned",
		fmt.Sprintf("%s provisioned as %s", claim.Spec.Type, instance.ID))
	return ctrl.Result{}, false, nil
}

// provisionInstance asks the provisioner for the claim's database, with the
// claim's requirements where the provisioner can take them.
//
// A claim that asks for a Postgres version, an extension or a volume through
// a provisioner that cannot answer any of those is refused rather than
// provisioned as though it had not asked. The alternative — provision it and
// hope — is the exact failure this feature exists to remove, moved one
// provider along.
func provisionInstance(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	resource naming.Resource,
	provisioner database.Provisioner,
) (database.Instance, error) {
	requirements := claimRequirements(claim)
	if requirements.Empty() {
		return provisioner.Provision(ctx, resource)
	}
	capable, ok := provisioner.(database.CapableProvisioner)
	if !ok {
		return database.Instance{}, fmt.Errorf(
			"%w: this claim asks for a Postgres version, extensions or storage, and connection %q cannot be "+
				"asked for any of them — claim through a %s connection, which provisions into this cluster, "+
				"or drop config.postgres from the claim",
			database.ErrUnsatisfiable, claim.Connection(), database.ProviderCNPG)
	}
	return capable.ProvisionWith(ctx, resource, requirements)
}

// setServerCertificateCondition records which authority signed the database
// this claim binds, and removes the condition for a provider that does not
// say — a hosted database, whose certificate a public root already vouches
// for and about which the platform has no opinion to offer.
//
// It is written on every reconcile rather than once, because it is the one
// place an operator sees a migration land: a database provisioned before the
// platform had a CA stays on its own until the reconcile that patches the
// certificates block onto it, and the condition flips with the Cluster.
func setServerCertificateCondition(
	claim *kitchenv1alpha1.ResourceClaim,
	authority database.CertificateAuthority,
) {
	switch authority {
	case database.CAPlatform:
		setClaimCondition(claim, condServerCertificate, metav1.ConditionTrue, ReasonPlatformCA,
			"the database serves a certificate issued by the platform's internal CA "+
				"("+InternalCACertificateName+"), which is the one authority everything "+
				"Kitchen runs is signed by; the binding carries it and connects verify-full")
	case database.CAProvider:
		setClaimCondition(claim, condServerCertificate, metav1.ConditionFalse, ReasonProviderCA,
			"the database serves a certificate signed by an authority its own operator "+
				"generated for it, because the platform has no internal CA to issue from — "+
				"cert-manager is not serving, or has not issued "+InternalCACertificateName+
				" yet. The connection is still verify-full against the certificate the "+
				"binding carries; what differs is who vouches for it")
	default:
		meta.RemoveStatusCondition(&claim.Status.Conditions, condServerCertificate)
	}
}

// claimRequirements reads the claim's spec.config into what the provisioner
// takes. The two vocabularies are kept apart on purpose: the CRD's is what
// somebody writes, the provider package's is what a provisioner answers, and
// neither should have to move because the other did.
func claimRequirements(claim *kitchenv1alpha1.ResourceClaim) database.Requirements {
	cfg := claim.Postgres()
	return database.Requirements{
		Version:      cfg.Version,
		Extensions:   cfg.Extensions,
		StorageSize:  cfg.Storage.Size,
		StorageClass: cfg.Storage.StorageClass,
	}
}

// claimBrancher is the preview half of a contract's provisioner as the
// branch machinery below sees it: a resource of the preview's own, created
// and torn down by name, whose binding becomes the data of the preview's
// Secret. A database branch and a preview's bucket are the same thing here,
// which is why the machinery is written once and each contract adapts its
// provisioner to it.
type claimBrancher interface {
	createBranch(ctx context.Context, instanceID, name string) (claimBranchResult, error)
	deleteBranch(ctx context.Context, instanceID, branchID string) error
	// idler is the optional parking half (#294): a preview's own resource
	// taken down to no compute while the preview is parked and brought back
	// on wake. nil for a contract with nothing to park — a bucket, an OAuth
	// client — and for a provisioner whose implementation cannot.
	//
	// It is a method on the brancher rather than a type assertion at the
	// call site because a contract with two provisioners has two answers:
	// a CloudNativePG branch parks and a Neon one suspends itself, and only
	// the adapter holding the provisioner knows which it has.
	idler() claimIdler
}

// claimIdler parks and unparks one preview's resource. Both operations are
// idempotent and tolerant of a resource that is no longer there: a park that
// fails is a preview that keeps running, which is the state the platform was
// in before any of this existed, and never a reason to wedge a claim.
type claimIdler interface {
	idleBranch(ctx context.Context, branchID string) error
	wakeBranch(ctx context.Context, branchID string) error
}

// claimBranchResult is what a contract answers for a preview's resource:
// the provider-side identifier, the provenance it declares, and the Secret
// data of its binding.
type claimBranchResult struct {
	ID         string
	Provenance string
	Data       map[string][]byte
}

// databaseBrancher is a database provisioner as reconcileBranches sees it.
//
// It carries the claim's name as well as the provisioner, because a branch's
// binding is composed the way the shared one is — and what a binding says
// about its certificate authority is a fact about the claim, not about the
// database behind it (#456).
type databaseBrancher struct {
	provisioner database.Provisioner
	claim       string
}

func (b databaseBrancher) createBranch(ctx context.Context, instanceID, name string) (claimBranchResult, error) {
	branch, err := b.provisioner.CreateBranch(ctx, instanceID, name)
	if err != nil {
		return claimBranchResult{}, err
	}
	return claimBranchResult{
		ID:         branch.ID,
		Provenance: string(branch.Provenance),
		Data:       databaseBindingData(b.claim, branch.Binding),
	}, nil
}

func (b databaseBrancher) deleteBranch(ctx context.Context, instanceID, branchID string) error {
	return b.provisioner.DeleteBranch(ctx, instanceID, branchID)
}

// idler is the CloudNativePG half of the postgres contract: a preview's own
// Cluster hibernates with its preview. Neon is not an IdlingProvisioner and
// answers nil — its compute suspends itself, so there is nothing to ask for.
func (b databaseBrancher) idler() claimIdler {
	idling, ok := b.provisioner.(database.IdlingProvisioner)
	if !ok {
		return nil
	}
	return branchIdler{idle: idling.IdleBranch, wake: idling.WakeBranch}
}

// databaseStager is a database provisioner as the stage machinery sees it. A
// nil provisioner, which is finalization with the Connection gone, asks
// nothing of anybody.
func databaseStager(claim *kitchenv1alpha1.ResourceClaim, provisioner database.Provisioner) claimStager {
	if provisioner == nil {
		return claimStager{}
	}
	return claimStager{
		provision: func(
			ctx context.Context, _ *kitchenv1alpha1.Environment, res naming.Resource,
		) (claimStageResult, error) {
			instance, err := provisionInstance(ctx, claim, res, provisioner)
			if err != nil {
				return claimStageResult{}, err
			}
			return claimStageResult{
				ID: instance.ID, Name: instance.Name, Residency: instance.Region,
				Data: databaseBindingData(claim.Name, instance.Binding),
			}, nil
		},
		deprovision: provisioner.Deprovision,
		idler:       databaseBrancher{provisioner: provisioner, claim: claim.Name}.idler(),
	}
}

// branchIdler is one provisioner's two parking methods as claimIdler. It is a
// pair of functions rather than another adapter type per contract because the
// two signatures are identical across every provider package and an interface
// per package would be five copies of one idea.
type branchIdler struct {
	idle func(ctx context.Context, branchID string) error
	wake func(ctx context.Context, branchID string) error
}

func (b branchIdler) idleBranch(ctx context.Context, branchID string) error {
	return b.idle(ctx, branchID)
}
func (b branchIdler) wakeBranch(ctx context.Context, branchID string) error {
	return b.wake(ctx, branchID)
}

// databaseBindingData is a database binding as its Secret carries it. The
// keys are the vocabulary Project.spec.env's fromResourceClaim selects on.
//
// `ca` is written only where there is one, on the same terms as the object
// store's `caCert` (#433): a key present and empty reads to an application as
// an authority that vouches for nothing, which is the one thing a binding
// must never be able to say. A hosted database whose certificate the host's
// roots already vouch for carries no such key.
//
// **A binding that carries an authority names the file it is mounted as**
// (#456). The provisioner composes the URL knowing only that it has a
// certificate to hand over, so it asks for `sslmode=require`; the claim
// contract is what knows the claim's name, and so what the Environment
// reconciler will mount that certificate as in every workload reading this
// binding. The two facts are set here in one place, from one condition, which
// is what makes the invariant hold: the URL names a path exactly when the
// `ca` key that path is mounted from is there.
//
// That is the whole of what turns `require` into `verify-full` for an
// application nobody has touched — and it is the same value for a preview's
// own branch as for production's, because the path carries the claim rather
// than the resource behind it.
func databaseBindingData(claimName string, binding database.Binding) map[string][]byte {
	data := map[string][]byte{
		"url":      []byte(binding.URL),
		"host":     []byte(binding.Host),
		"port":     []byte(binding.Port),
		"user":     []byte(binding.User),
		"password": []byte(binding.Password),
		"database": []byte(binding.Database),
	}
	if binding.CA != "" {
		data[contract.BindingKeyCA] = []byte(binding.CA)
		data["url"] = []byte(verifiedAgainst(binding.URL, contract.CAFile(claimName)))
	}
	return data
}

// verifiedAgainst points a Postgres URL at the certificate file the platform
// mounts for this claim: `sslmode=verify-full`, the one mode libpq, pgx and
// node-postgres all read the same way, and `sslrootcert` naming the mount.
//
// A URL that cannot be parsed is handed back untouched. It keeps whatever the
// provisioner asked for — `require`, for the one provisioner that hands over
// a certificate — which is the safe half of the invariant to fail on: a
// binding that verifies less than it could, never one naming a file that is
// not there.
func verifiedAgainst(raw, caFile string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	query := parsed.Query()
	query.Del("sslmode")
	query.Del("sslrootcert")
	// Assembled rather than re-encoded, so the path stays legible: Encode
	// percent-escapes every "/" in it. Every client decodes that again, and
	// nobody reading their own connection string should have to.
	verify := "sslmode=verify-full&sslrootcert=" + caFile
	if rest := query.Encode(); rest != "" {
		verify = rest + "&" + verify
	}
	parsed.RawQuery = verify
	return parsed.String()
}

// reconcileBranches keeps the provider-side branches in step with the
// project's preview Environments: one branch and one binding Secret per live
// preview while the claim's preview mode gives previews a resource of their
// own (branching), none otherwise, and a deleted Environment's branch torn
// down before this controller's finalizer lets it go. A returned error is
// also recorded on the PreviewBranchesReady condition; the claim itself
// stays bound.
func (r *ResourceClaimReconciler) reconcileBranches(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	projectName string,
	brancher claimBrancher,
	appNS string,
	provider string,
	branching bool,
) error {

	previous := map[string]kitchenv1alpha1.ClaimBranch{}
	for _, branch := range claim.Status.Branches {
		previous[branch.Environment] = branch
	}

	environments := &kitchenv1alpha1.EnvironmentList{}
	if err := r.List(ctx, environments, client.InNamespace(claim.Namespace)); err != nil {
		return r.branchesNotReady(claim, "ListFailed", err)
	}

	kept := make([]kitchenv1alpha1.ClaimBranch, 0, len(claim.Status.Branches)+1)
	for i := range environments.Items {
		env := &environments.Items[i]
		if env.Spec.ProjectRef.Name != projectName || env.Spec.Type != kitchenv1alpha1.EnvironmentPreview {
			continue
		}
		if !env.DeletionTimestamp.IsZero() || !branching {
			// A preview on its way out, or branching switched off: the branch
			// and its Secret go, then the finalizer.
			if branch, ok := previous[env.Name]; ok {
				if err := r.deleteBranch(ctx, claim, brancher, appNS, branch); err != nil {
					kept = append(kept, branch)
					claim.Status.Branches = kept
					return r.branchesNotReady(claim, "BranchTeardownFailed", err)
				}
				delete(previous, env.Name)
			}
			if controllerutil.RemoveFinalizer(env, claimBranchFinalizer) {
				if err := r.Update(ctx, env); err != nil {
					return r.branchesNotReady(claim, "BranchTeardownFailed", err)
				}
			}
			continue
		}

		// The finalizer goes on before the branch exists, so there is never a
		// branch whose Environment this controller has no hold on.
		if controllerutil.AddFinalizer(env, claimBranchFinalizer) {
			if err := r.Update(ctx, env); err != nil {
				return r.branchesNotReady(claim, "BranchFailed", err)
			}
		}
		_, existed := previous[env.Name]
		branch, err := r.ensureBranch(ctx, claim, brancher, appNS, env.Name, previous)
		if err != nil {
			claim.Status.Branches = kept
			return r.branchesNotReady(claim, branchReason(err), err)
		}
		// A preview that has parked takes its own infrastructure down with
		// it, and a preview that has woken brings it back (#294). It is done
		// after the branch is in hand so that a branch created while the
		// environment was already parked is parked on the same pass rather
		// than running until something else moves.
		if err := parkBranch(ctx, brancher.idler(), env, &branch); err != nil {
			kept = append(kept, branch)
			claim.Status.Branches = kept
			return r.branchesNotReady(claim, "BranchParkFailed", err)
		}
		kept = append(kept, branch)
		delete(previous, env.Name)
		if !existed {
			// A branch this claim did not have before: sign and keep the
			// provider's declaration for it, naming the preview — the branch
			// is what that environment's workload reads, so the branch's
			// provenance is the one its policy is judged on.
			r.recordDataClassDeclaration(ctx, claim, env.Name, branch.Provenance, provider)
		}
	}

	// Whatever is left over belongs to Environments that no longer exist.
	for _, branch := range previous {
		if err := r.deleteBranch(ctx, claim, brancher, appNS, branch); err != nil {
			kept = append(kept, branch)
			claim.Status.Branches = kept
			return r.branchesNotReady(claim, "BranchTeardownFailed", err)
		}
	}
	claim.Status.Branches = kept

	if !branching {
		meta.RemoveStatusCondition(&claim.Status.Conditions, condBranchesReady)
		return nil
	}
	setClaimCondition(claim, condBranchesReady, metav1.ConditionTrue, "BranchesReady",
		fmt.Sprintf("%d preview branch(es) in place", len(kept)))
	return nil
}

// ensureBranch makes sure one preview Environment has its branch and binding
// Secret, reusing what a previous reconcile recorded.
//
// A preview's binding is composed when its branch is made and not recomposed
// after that, which the claim's own binding no longer is (#398). The two are
// not the same object: a preview lives as long as its pull request, so a
// binding written in its shape is never the years-old binding that fix is
// about — and this machinery is shared with the object store, whose provider
// mints a fresh secret key every time it is asked for a bucket, so asking
// again per preview per reconcile would rotate every preview's credential in
// a loop.
func (r *ResourceClaimReconciler) ensureBranch(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	brancher claimBrancher,
	appNS string,
	envName string,
	previous map[string]kitchenv1alpha1.ClaimBranch,
) (kitchenv1alpha1.ClaimBranch, error) {
	secretName := claimBranchSecretName(claim.Name, envName)
	if branch, ok := previous[envName]; ok {
		err := r.Get(ctx, types.NamespacedName{Namespace: appNS, Name: branch.SecretName}, &corev1.Secret{})
		if err == nil {
			return branch, nil
		}
		if !apierrors.IsNotFound(err) {
			return kitchenv1alpha1.ClaimBranch{}, err
		}
		// Secret gone: CreateBranch below finds the branch by name again and
		// recovers the binding.
	}

	branch, err := brancher.createBranch(ctx, claim.Status.InstanceID, envName)
	if err != nil {
		return kitchenv1alpha1.ClaimBranch{}, err
	}
	if err := r.writeBindingSecret(ctx, claim, appNS, secretName, branch.Data); err != nil {
		return kitchenv1alpha1.ClaimBranch{}, err
	}
	return kitchenv1alpha1.ClaimBranch{
		Environment: envName,
		ID:          branch.ID,
		SecretName:  secretName,
		Provenance:  branch.Provenance,
	}, nil
}

// parkBranch keeps a preview's own resource in step with the preview that
// reads it: parked while the environment is parked, running while it is
// awake (#294).
//
// The signal is the Environment's own `status.idle`, which the environment
// reconciler observes from the Deployment the autoscaler moves — so the
// database goes down on the same event the web process does, and comes back
// on the same one. There is no second timer and no second policy: an
// installation that does not idle environments idles nothing here either. A
// paused preview (#656) counts as parked too, read off its `spec.paused`
// through Parked, so a preview nobody is pushing to takes its database down
// with it and brings it back when it is resumed.
//
// A provider with nothing to park answers a nil idler and the branch is
// recorded as awake, whatever the environment is doing. That is the honest
// record: `status.idleReason` on the claim is where the provider says why.
//
// Waking is deliberately not blocking. The application's first request is
// what woke the environment and it may well arrive before Postgres is
// accepting connections — which is the ordinary cold start every scale-to-zero
// platform has, and the application's own retry is the answer to it. Holding
// the reconcile open until the database answered would hold every other claim
// of the project behind it.
func parkBranch(
	ctx context.Context,
	idler claimIdler,
	env *kitchenv1alpha1.Environment,
	branch *kitchenv1alpha1.ClaimBranch,
) error {
	if idler == nil {
		branch.Idle = false
		return nil
	}
	// Parked is idling under the autoscaler, or paused (#656): a paused
	// preview is parked for longer and for a different reason, and what it
	// does to the resource behind it is the same.
	parked := env.Parked()
	if parked == branch.Idle {
		return nil
	}
	if parked {
		if err := idler.idleBranch(ctx, branch.ID); err != nil {
			return fmt.Errorf("parking the resource behind preview %s: %w", env.Name, err)
		}
	} else if err := idler.wakeBranch(ctx, branch.ID); err != nil {
		return fmt.Errorf("waking the resource behind preview %s: %w", env.Name, err)
	}
	branch.Idle = parked
	return nil
}

// deleteBranch removes one branch at the provider and its binding Secret. A
// nil brancher (only during finalization with the Connection gone) skips
// the provider call rather than wedging deletion forever.
func (r *ResourceClaimReconciler) deleteBranch(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	brancher claimBrancher,
	appNS string,
	branch kitchenv1alpha1.ClaimBranch,
) error {
	if brancher != nil {
		if err := brancher.deleteBranch(ctx, claim.Status.InstanceID, branch.ID); err != nil {
			return err
		}
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: branch.SecretName, Namespace: appNS}}
	if err := r.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// branchReason tells a preview resource that is still coming up apart from
// one that failed. A database the platform runs itself takes minutes, and a
// condition that read "failed" for every one of them would teach everybody to
// ignore the word — the same distinction the claim's own phase makes.
func branchReason(err error) string {
	if errors.Is(err, database.ErrNotReady) || errors.Is(err, objectstore.ErrNotReady) ||
		errors.Is(err, inngest.ErrNotReady) || errors.Is(err, cache.ErrNotReady) {
		return reasonBranchProvisioning
	}
	return "BranchFailed"
}

// branchesNotReady records why the preview branches are not in step and hands
// the error back for the caller's requeue.
func (r *ResourceClaimReconciler) branchesNotReady(claim *kitchenv1alpha1.ResourceClaim, reason string, err error) error {
	setClaimCondition(claim, condBranchesReady, metav1.ConditionFalse, reason, err.Error())
	return err
}

// releaseEnvironments drops this controller's finalizer from every preview
// Environment of the claim's project — the recorded branches and any stray a
// failed reconcile left behind.
func (r *ResourceClaimReconciler) releaseEnvironments(ctx context.Context, claim *kitchenv1alpha1.ResourceClaim) error {
	environments := &kitchenv1alpha1.EnvironmentList{}
	if err := r.List(ctx, environments, client.InNamespace(claim.Namespace)); err != nil {
		return err
	}
	for i := range environments.Items {
		env := &environments.Items[i]
		if env.Spec.ProjectRef.Name != claim.Spec.ProjectRef.Name {
			continue
		}
		if controllerutil.RemoveFinalizer(env, claimBranchFinalizer) {
			if err := r.Update(ctx, env); err != nil {
				return err
			}
		}
	}
	return nil
}

// provisionerFor builds the database provisioner for a Connection, reading
// the API token from its credentials secret. The token never appears in any
// status, log line or error this controller writes.
//
// A Connection that names no credentials secret is not an error here: the
// self-hosted provider has no credential at all, because it provisions into
// this cluster with the operator's own account. That is the one provider it
// is true of, and the Connection CRD refuses an empty credentialsSecretRef
// for every other.
func (r *ResourceClaimReconciler) provisionerFor(ctx context.Context, conn *kitchenv1alpha1.Connection) (database.Provisioner, error) {
	token := ""
	if secretName := conn.Spec.CredentialsSecretRef.Name; secretName != "" {
		creds := &corev1.Secret{}
		key := types.NamespacedName{Namespace: conn.Namespace, Name: secretName}
		if err := r.Get(ctx, key, creds); err != nil {
			return nil, err
		}
		token = string(creds.Data[databaseTokenKey])
		if token == "" {
			return nil, fmt.Errorf("credentials secret %q has no %q key", secretName, databaseTokenKey)
		}
	}

	factory := r.Databases
	if factory == nil {
		factory = database.Default
	}
	return factory(database.Options{
		Connection: conn,
		Token:      token,
		Cluster:    r.Client,
		Namespace:  r.databaseNamespace(ctx),
		// The platform's own CA, for the one provider that provisions into
		// this cluster. It is named unconditionally: whether it is there is
		// the provisioner's to find out, and an installation whose CA has not
		// issued yet is a state it handles rather than one this has to
		// predict. See internal/provider/database/cnpg_tls.go.
		ServerCAIssuer: InternalCAClusterIssuerName,
	})
}

// databaseNamespace is where a self-hosted provisioner puts its databases —
// the singleton's spec.databases.namespace, and the compiled-in default when
// there is no singleton to read (a test cluster, or an operator running
// before the platform object lands). It is deliberately not a project's
// application namespace: that namespace is deleted with its project, and a
// claim under deletionPolicy Retain has to survive exactly that.
func (r *ResourceClaimReconciler) databaseNamespace(ctx context.Context) string {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := r.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
		return database.DefaultDatabaseNamespace
	}
	if namespace := kitchen.Spec.Databases.Namespace; namespace != "" {
		return namespace
	}
	return database.DefaultDatabaseNamespace
}

// provisionerForClaim resolves the claim's Connection first; used by
// finalization, where the Connection may already be gone.
func (r *ResourceClaimReconciler) provisionerForClaim(ctx context.Context, claim *kitchenv1alpha1.ResourceClaim) (database.Provisioner, error) {
	conn := &kitchenv1alpha1.Connection{}
	key := types.NamespacedName{Namespace: claim.Namespace, Name: claim.Connection()}
	if err := r.Get(ctx, key, conn); err != nil {
		return nil, err
	}
	return r.provisionerFor(ctx, conn)
}

// writeBindingSecret writes one binding into the project namespace, whose
// keys are the vocabulary Project.spec.env's fromResourceClaim selects on —
// each contract's own, spelled by the contract.
func (r *ResourceClaimReconciler) writeBindingSecret(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	appNS, name string,
	data map[string][]byte,
) error {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: appNS}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		secret.Labels = map[string]string{
			labelProject: claim.Spec.ProjectRef.Name,
			labelClaim:   claim.Name,
			// The claim's own namespace, because the binding is in the
			// application's: it is what mapBindingSecretToClaim addresses
			// the claim by when one of these Secrets changes.
			labelClaimNamespace: claim.Namespace,
			labelManagedByKey:   labelManagedByValue,
		}
		secret.Data = data
		return nil
	})
	return err
}

// hasBinding reports whether this claim already has the binding named — an
// instance recorded on the status and the Secret still in the namespace.
// Deleting that Secret is what makes a claim fall back through provisioning
// and get its binding written again, which is why its absence is not an
// error.
func (r *ResourceClaimReconciler) hasBinding(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	appNS, name string,
) (bool, error) {
	if claim.Status.InstanceID == "" {
		return false, nil
	}
	err := r.Get(ctx, types.NamespacedName{Namespace: appNS, Name: name}, &corev1.Secret{})
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

func claimBranchSecretName(claim, environment string) string {
	return claim + "-binding-" + environment
}
