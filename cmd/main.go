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

package main

import (
	"crypto/tls"
	"flag"
	"os"
	"path/filepath"
	"strings"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayv1beta1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/activity"
	"github.com/Bermos/Kitchen/internal/api"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/controller"
	"github.com/Bermos/Kitchen/internal/detection"
	"github.com/Bermos/Kitchen/internal/flows"
	"github.com/Bermos/Kitchen/internal/k8sevents"
	"github.com/Bermos/Kitchen/internal/notify"
	"github.com/Bermos/Kitchen/internal/receiver"
	"github.com/Bermos/Kitchen/internal/registryclient"
	"github.com/Bermos/Kitchen/internal/registrytoken"
	"github.com/Bermos/Kitchen/internal/ui"
	"github.com/Bermos/Kitchen/internal/usage"
	"github.com/Bermos/Kitchen/internal/version"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(kitchenv1alpha1.AddToScheme(scheme))
	utilruntime.Must(gatewayv1.Install(scheme))
	// ReferenceGrant is v1beta1: it is what lets a protected preview's route
	// point at the forward-auth gate in another namespace.
	utilruntime.Must(gatewayv1beta1.Install(scheme))
	// +kubebuilder:scaffold:scheme
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var gitWebhookAddr string
	var registryTokenAddr string
	var previewGateImage string
	var qualityGateImage string
	var previewGateServiceAccount string
	var backupImage string
	var backupServiceAccount string
	var apiAddr string
	var apiAudiences string
	var uiClientID string
	var selfUpdate controller.SelfUpdateConfig
	addonFlags := controller.AddonFlags{
		ServiceAccounts: controller.EntryValues{},
		Repositories:    controller.EntryValues{},
		Versions:        controller.EntryValues{},
		Images:          controller.EntryValues{},
		Timeouts:        controller.EntryValues{},
	}
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&gitWebhookAddr, "git-webhook-bind-address", ":8090",
		"The address the git webhook receiver binds to.")
	flag.StringVar(&registryTokenAddr, "registry-token-bind-address", ":8093",
		"The address the bundled registry's token service binds to.")
	flag.StringVar(&qualityGateImage, "quality-gate-image", "",
		"Image the publisher that carries a quality gate's findings out of its pod runs, the image the "+
			"continuous re-evaluation pass runs its two halves from, and the image the init container "+
			"that prepares a workload's volumes runs. It is this "+
			"operator's own image — all four are further binaries in it — and a pod cannot read its own "+
			"image back, so the chart passes it in. Without it, configured gates never run, nothing "+
			"is rescanned, and an environment whose project prepares a volume is refused with a sentence.")
	flag.StringVar(&previewGateImage, "preview-gate-image", "",
		"Image the forward-auth gate for protected previews runs. It is this operator's own image — "+
			"the gate is a second binary in it — and a pod cannot read its own image back, so the chart passes it in. "+
			"Without it, previews that ask to be protected get no route at all.")
	flag.StringVar(&previewGateServiceAccount, "preview-gate-service-account", "",
		"ServiceAccount the forward-auth gate runs as. It is separate from the manager's, and bound to a "+
			"read-only role on projects and kitchens, because the gate resolves who is on a project itself "+
			"rather than asking the REST API. The chart creates it and passes the name in, since only the "+
			"chart knows its release-name prefix. Without it the gate reads nothing and refuses every "+
			"protected preview.")
	flag.StringVar(&backupImage, "backup-image", "",
		"Image the scheduled backup's CronJob runs. It is this operator's own image — /backup is a "+
			"second binary in it, so that the archive and the code that reads it are the same release — "+
			"and a pod cannot read its own image back, so the chart passes it in. Without it a "+
			"configured schedule reports that it cannot be created.")
	flag.StringVar(&backupServiceAccount, "backup-service-account", "",
		"ServiceAccount a scheduled backup runs as. It is separate from the manager's so that the "+
			"grant is legible in one file and gone with the release — not smaller: a backup reads every "+
			"credential the platform holds. The chart creates it and passes the name in, since only the "+
			"chart knows its release-name prefix.")
	flag.StringVar(&apiAddr, "api-bind-address", ":8092",
		"The address the REST API binds to.")
	flag.StringVar(&apiAudiences, "api-audiences", "",
		"Comma-separated token audiences the API accepts on top of the identity provider's issuer "+
			"and the API's own external URL, both of which come from the Kitchen object.")
	flag.StringVar(&uiClientID, "ui-client-id", "kitchen-ui",
		"OAuth client id the dashboard signs in as. The chart seeds the identity provider "+
			"with the same id, so this only changes for installations that renamed that client. It is also "+
			"the whole of the API's platform-client list: a token naming any other client in `azp` — an "+
			"application's own client, registered by an oidcClient claim — is refused rather than honoured "+
			"as the person who signed in to that application.")
	// Self-update. These are flags rather than fields on the Kitchen
	// singleton because the singleton is a post-install hook and is not
	// re-applied on upgrade, so a chart value flipped in a `helm upgrade`
	// would never reach the operator; the Deployment is re-applied every
	// time. An empty chart reference disables the feature outright.
	flag.StringVar(&selfUpdate.Chart, "self-update-chart", "",
		"Chart reference the platform upgrades itself from, e.g. oci://ghcr.io/bermos/charts/kitchen. "+
			"Empty disables self-update, which is the default: the upgrade runs as a job bound to cluster-admin, "+
			"so the chart only passes this when selfUpdate.enabled is set.")
	flag.StringVar(&selfUpdate.Release, "self-update-release", "kitchen",
		"Helm release name the self-update upgrades, which is whatever this installation was installed as.")
	flag.StringVar(&selfUpdate.ServiceAccount, "self-update-service-account", "",
		"ServiceAccount the self-update job runs as. It is separate from the manager's, and bound to "+
			"cluster-admin, because a helm upgrade of this chart applies CRDs, ClusterRoles and the namespace.")
	flag.StringVar(&selfUpdate.HelmImage, "self-update-image", controller.DefaultHelmImage,
		"Image the self-update job runs helm from.")
	flag.DurationVar(&selfUpdate.Timeout, "self-update-timeout", controller.DefaultSelfUpdateTimeout,
		"How long helm is given to complete a self-update. It waits for the whole release, StatefulSets included.")
	flag.BoolVar(&selfUpdate.AllowMinor, "self-update-allow-minor", false,
		"Allow a self-update that crosses a minor version. While Kitchen is pre-1.0 the minor is where breaking "+
			"changes land, so those upgrades are opted into separately.")
	// Installing the platform's own dependencies. Flags for the same reason
	// self-update's are: the account is the chart's to create, so the chart
	// is what says whether the operator may use one. Whether it does is
	// spec.install on the Addon of that name.
	//
	// They take a catalogue entry rather than being written once per
	// dependency, so that adding an entry adds a file and no flags.
	flag.Var(addonFlags.ServiceAccounts, "addon-service-account",
		"ServiceAccount an addon's install job runs as, as <entry>=<name>; repeatable. It is separate from "+
			"the manager's, and bound to cluster-admin where the entry's install applies CRDs and "+
			"ClusterRoles. An entry with no account here cannot be installed by this installation, which is "+
			"the default for every entry.")
	flag.Var(addonFlags.Repositories, "addon-chart-repository",
		"Helm repository an addon's charts are pulled from, as <entry>=<url>; repeatable. Point it at a "+
			"mirror for a cluster that cannot reach the upstream index.")
	flag.Var(addonFlags.Versions, "addon-chart-version",
		"Version of one of an addon's charts, as <entry>/<chart>=<version>; repeatable. Each entry pins its "+
			"own, and the pins are chosen together where an entry installs several.")
	flag.Var(addonFlags.Images, "addon-install-image",
		"Image an addon's install job runs helm from, as <entry>=<image>; repeatable. Empty takes the "+
			"operator's own default.")
	flag.Var(addonFlags.Timeouts, "addon-install-timeout",
		"How long helm is given for each of an addon's installs, as <entry>=<duration>; repeatable. Every "+
			"one waits for its workloads to be ready, not merely for manifests to be accepted.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// An addon flag naming an entry this binary has no catalogue entry for is
	// a misconfiguration worth failing on: the chart granted a cluster-admin
	// account for something that will never be installed, and a silent
	// no-op would leave it granted and unexplained.
	addonInstalls, err := addonFlags.Installs()
	if err != nil {
		setupLog.Error(err, "invalid addon configuration")
		os.Exit(1)
	}

	// First line in the log, so a bug report says which release it came from.
	setupLog.Info("starting kitchen", "version", version.Version)

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("disabling http/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Create watchers for metrics and webhooks certificates
	var metricsCertWatcher, webhookCertWatcher *certwatcher.CertWatcher

	// Initial webhook TLS options
	webhookTLSOpts := tlsOpts

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		var err error
		webhookCertWatcher, err = certwatcher.New(
			filepath.Join(webhookCertPath, webhookCertName),
			filepath.Join(webhookCertPath, webhookCertKey),
		)
		if err != nil {
			setupLog.Error(err, "Failed to initialize webhook certificate watcher")
			os.Exit(1)
		}

		webhookTLSOpts = append(webhookTLSOpts, func(config *tls.Config) {
			config.GetCertificate = webhookCertWatcher.GetCertificate
		})
	}

	webhookServer := webhook.NewServer(webhook.Options{
		TLSOpts: webhookTLSOpts,
	})

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// TODO(user): If you enable certManager, uncomment the following lines:
	// - [METRICS-WITH-CERTS] at config/default/kustomization.yaml to generate and use certificates
	// managed by cert-manager for the metrics server.
	// - [PROMETHEUS-WITH-CERTS] at config/prometheus/kustomization.yaml for TLS certification.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		var err error
		metricsCertWatcher, err = certwatcher.New(
			filepath.Join(metricsCertPath, metricsCertName),
			filepath.Join(metricsCertPath, metricsCertKey),
		)
		if err != nil {
			setupLog.Error(err, "to initialize metrics certificate watcher", "error", err)
			os.Exit(1)
		}

		metricsServerOptions.TLSOpts = append(metricsServerOptions.TLSOpts, func(config *tls.Config) {
			config.GetCertificate = metricsCertWatcher.GetCertificate
		})
	}

	// controller-runtime stopped enabling the client-side rate limiter by
	// default in 0.21: `GetConfigOrDie` used to hand back QPS 20 and burst 30,
	// and now hands back a config with no client-side bound at all, leaving
	// the API server's own priority and fairness queues to absorb whatever the
	// operator asks of them. Upstream removed it deliberately and documents
	// setting it back as the supported way to have it, so this is a choice
	// rather than a workaround: the numbers are set here so that an
	// installation behaves after the upgrade as it did before it, and removing
	// them is an operator's decision to take on its own.
	//
	// Note what the two numbers bound. A `rest.Config`'s limiter is a token
	// bucket per REST client, and controller-runtime builds one per GVK, so
	// the figure is 20 queries a second for each kind the cached client
	// reaches — plus a bucket of its own for the uncached reader and another
	// for the pod-log clientset. It is a brake on any single kind running
	// away, not a ceiling on the process.
	restConfig := ctrl.GetConfigOrDie()
	restConfig.QPS = 20
	restConfig.Burst = 30

	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "cc18c917.bermos.dev",
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{
				// The only thing that reads events through the cache is the
				// Warning recorder, and a Normal event is the cluster
				// narrating itself, so the informer is filtered at the API
				// server rather than in Go: what it holds is then what
				// somebody will actually ask about. The component survey is
				// unaffected — it reads events through the uncached reader,
				// because field selectors are not served by the cache.
				&corev1.Event{}: {Field: fields.OneTermEqualSelector("type", corev1.EventTypeWarning)},
				// Leases are read for one thing only: the clock-sync check
				// compares each kubelet's heartbeat with the operator's own
				// clock. Narrowing the informer to the node-lease namespace
				// keeps it from holding every leader-election lease in the
				// cluster to answer a question about the nodes.
				&coordinationv1.Lease{}: {
					Namespaces: map[string]cache.Config{controller.NodeLeaseNamespace: {}},
				},
			},
		},
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	operatorNamespace := os.Getenv("POD_NAMESPACE")
	if operatorNamespace == "" {
		operatorNamespace = "kitchen-system"
	}

	// The activity recorder feeds the dashboard's recent-activity feed.
	// One notifier for the whole process. It has two feeds and they are
	// deliberately different streams: the activity recorder below, which is
	// what a reconciler having done something turns into, and the signal
	// evaluation loop, which hands it each recorded transition directly
	// (#471). A condition that opens and resolves forty times while a node
	// flaps belongs in the history and not in the feed a person reads.
	notifier := &notify.Notifier{
		Client:    mgr.GetClient(),
		Namespace: controller.PlatformNamespace,
	}

	// It is shared by the reconcilers and the API, writes into the telemetry
	// store best-effort, and costs nothing on installations without one.
	recorder := &activity.Recorder{
		Client:    mgr.GetClient(),
		Namespace: controller.PlatformNamespace,
		Singleton: controller.KitchenSingletonName,
		// Outbound notifications read the same stream (issue #77): a
		// reconciler that records what it did notifies about it for free, and
		// nothing is ever notified that is not also in the feed. The sink only
		// queues delivery objects; the requests themselves are
		// NotificationDeliveryReconciler's, off every reconcile path.
		Sink: notifier,
	}

	// One audit recorder for the whole process, shared by every reconciler
	// and by the REST API. It has to be one: the chain's next hash is a
	// function of its last, so two of them would produce two chains — which
	// is also why the chart refuses a second replica while the audit log is
	// on (see internal/audit).
	auditor := &audit.Recorder{
		Client: mgr.GetClient(),
		// The chain's head is read back on the very next append, so it is
		// read straight from the API server: a cached read would hand back
		// the version before the last write and every append after the first
		// would conflict with itself.
		Reader:    mgr.GetAPIReader(),
		Namespace: controller.PlatformNamespace,
		Singleton: controller.KitchenSingletonName,
	}

	if err = (&controller.KitchenReconciler{
		Client:                    mgr.GetClient(),
		Scheme:                    mgr.GetScheme(),
		PreviewGateImage:          previewGateImage,
		PreviewGateServiceAccount: previewGateServiceAccount,
		BackupImage:               backupImage,
		BackupServiceAccount:      backupServiceAccount,
		Addons:                    addonInstalls,
		Audit:                     auditor,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Kitchen")
		os.Exit(1)
	}
	if err = (&controller.AddonReconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		APIReader: mgr.GetAPIReader(),
		Installs:  addonInstalls,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Addon")
		os.Exit(1)
	}
	if err = (&controller.ConnectionReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		Audit:  auditor,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Connection")
		os.Exit(1)
	}
	if err = (&controller.ProjectReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		Audit:  auditor,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Project")
		os.Exit(1)
	}
	if err = (&controller.BuildReconciler{
		Client:           mgr.GetClient(),
		Scheme:           mgr.GetScheme(),
		Activity:         recorder,
		Audit:            auditor,
		QualityGateImage: qualityGateImage,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Build")
		os.Exit(1)
	}
	if err = (&controller.ReleaseReconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Activity:  recorder,
		Audit:     auditor,
		APIReader: mgr.GetAPIReader(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Release")
		os.Exit(1)
	}
	if err = (&controller.EnvironmentReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Activity: recorder,
		Audit:    auditor,
		// The same image the quality gate publisher and the rescan halves
		// run from, and for the same reason: `/volume-init` is another
		// binary in this operator's own image, and a pod cannot read its own
		// image back.
		OperatorImage: qualityGateImage,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Environment")
		os.Exit(1)
	}
	if err = (&controller.PromotionReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Activity: recorder,
		Audit:    auditor,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Promotion")
		os.Exit(1)
	}
	if err = (&controller.ExceptionReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		Audit:  auditor,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Exception")
		os.Exit(1)
	}
	if err = (&controller.AccessReviewReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		Audit:  auditor,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "AccessReview")
		os.Exit(1)
	}
	if err = (&controller.DomainReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		Audit:  auditor,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Domain")
		os.Exit(1)
	}
	if err = (&controller.ResourceClaimReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Activity: recorder,
		Audit:    auditor,
		Reader:   mgr.GetAPIReader(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "ResourceClaim")
		os.Exit(1)
	}
	if err = (&controller.PlatformUpdateReconciler{
		Client:         mgr.GetClient(),
		Scheme:         mgr.GetScheme(),
		SelfUpdate:     selfUpdate,
		CurrentVersion: version.Version,
		Activity:       recorder,
		Audit:          auditor,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "PlatformUpdate")
		os.Exit(1)
	}
	if err = (&controller.NotificationSubscriptionReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "NotificationSubscription")
		os.Exit(1)
	}
	if err = (&controller.NotificationDeliveryReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "NotificationDelivery")
		os.Exit(1)
	}
	// The platform's own certificate authority, and the certificate the
	// telemetry store serves. Driven by the connection secrets the chart
	// writes rather than by the Kitchen singleton, because the singleton is a
	// post-install hook and the store's pod waits for its certificate — see
	// InternalTLSReconciler.
	if err = (&controller.InternalTLSReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "InternalTLS")
		os.Exit(1)
	}
	if err = (&controller.SavedQueryReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Activity: recorder,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "SavedQuery")
		os.Exit(1)
	}
	setupLog.Info("self-update", "enabled", selfUpdate.Enabled(),
		"chart", selfUpdate.Chart, "allowMinor", selfUpdate.AllowMinor)
	setupLog.Info("addons", "permitted", addonInstalls.Permitted())
	// +kubebuilder:scaffold:builder

	// The receiver carries the activity recorder because it is where a pull
	// request from a fork is refused (#422): no Build is created, so nothing
	// downstream would ever have the event to record.
	if err := mgr.Add(&receiver.GitWebhookReceiver{
		Client:    mgr.GetClient(),
		Namespace: operatorNamespace,
		BindAddr:  gitWebhookAddr,
		Activity:  recorder,
	}); err != nil {
		setupLog.Error(err, "unable to add git webhook receiver to manager")
		os.Exit(1)
	}

	// The token service the bundled registry trusts: where a project's own
	// registry account is checked and scoped to that project's repositories.
	// It runs on every replica and idles harmlessly on an installation with
	// no registry, so it is added unconditionally.
	registryAccounts := &registrytoken.ClusterAccounts{Client: mgr.GetClient(), Namespace: operatorNamespace}
	if err := mgr.Add(&registrytoken.Server{
		Accounts: registryAccounts,
		BindAddr: registryTokenAddr,
		Path:     controller.RegistryTokenPath,
	}); err != nil {
		setupLog.Error(err, "unable to add the registry token service to manager")
		os.Exit(1)
	}

	// The flow collector follows Hubble Relay and ships flow observations
	// into the telemetry store — the traffic view's data, and one row per
	// request the platform's edge served. It idles until the Kitchen object
	// names a relay address, so it can be added unconditionally.
	//
	// It is built here rather than inline in the Add below because the API
	// holds on to it: the follower is the only thing that sees Relay's
	// LostEvent notices, so its loss ledger is the only evidence the platform
	// has that a request count under-reports.
	flowCollector := &flows.Collector{
		Client: mgr.GetClient(),
	}
	if err := mgr.Add(flowCollector); err != nil {
		setupLog.Error(err, "unable to add the flow collector to manager")
		os.Exit(1)
	}

	// Background evaluation of the signal catalogue: the same rules the
	// screens ask, run on an interval under the same leader lease, diffed
	// against the previous round and recorded as transitions. It is what
	// makes "this has been failing for four hours and nobody has touched it"
	// answerable at all — a round evaluated for a screen is thrown away with
	// the response. It idles until the Kitchen object names a store to record
	// into, so it is added unconditionally like the collectors above.
	//
	// It is built here rather than inline in its own Add below for the reason
	// the flow collector above is: the API holds on to it. The history says
	// what a condition looked like when it fired, and this is the only thing
	// in the process that knows what the same condition says now.
	evaluation := &detection.Loop{
		// The cached client, unlike the API's gather of the same catalogue:
		// a warm informer over the cluster's objects is a permanent cost, and
		// a reader that asks every minute for as long as the operator runs is
		// exactly what pays for one.
		Client: mgr.GetClient(),
		// The follower's loss ledger, for the same reason the API gets it:
		// nothing else sees what Hubble reported dropping, and the loop runs
		// on the leader, which is where the follower runs too.
		Ingest: api.FlowIngest(flowCollector),
		// Where a recorded transition goes out. The loop is the only writer
		// of the history, so it is the only place a delivery can be queued
		// exactly once per transition.
		Notifier: notifier,
	}

	// The REST API. It authenticates every request against the platform's
	// identity provider, which it resolves from the Kitchen object at
	// request time — so it can be added here without waiting for the
	// platform to be configured. The dashboard rides on the same server:
	// static files outside /api/, resolved against the same Kitchen object.
	// The API reads one thing the manager's client cannot: a build's log off
	// the pod writing it, which is a subresource the kubelet serves. A
	// clientset that cannot be built is not fatal — the API then answers
	// builds' logs from the telemetry store alone, as it always did.
	var podLogs api.PodLogReader
	if clientset, err := kubernetes.NewForConfig(mgr.GetConfig()); err != nil {
		setupLog.Error(err, "container logs will be read from the telemetry store only")
	} else {
		podLogs = api.ClientsetPodLogs(clientset)
	}

	if err := mgr.Add(&api.Server{
		Client:  mgr.GetClient(),
		PodLogs: podLogs,
		// Pods and nodes are read through the uncached reader: the
		// introspection endpoints are the only thing that asks for them, and
		// caching them would mean watching every pod in the cluster.
		APIReader: mgr.GetAPIReader(),
		Namespace: operatorNamespace,
		BindAddr:  apiAddr,
		// What the chart permitted the operator to install. The addons
		// screen shows an entry that is not permitted alongside the one
		// value that would permit it, rather than hiding what the platform
		// could run.
		AddonsPermitted: addonPermitted(addonInstalls),
		ExtraAudiences:  splitList(apiAudiences),
		// The same id, for the other half of what it decides: the dashboard
		// is the one OAuth client this API will act on behalf of, so a token
		// naming an application's client is refused however valid it is.
		DashboardClientID: uiClientID,
		UI:                ui.Handler(api.UIConfig(mgr.GetClient(), uiClientID)),
		Activity:          recorder,
		Audit:             auditor,
		Version:           version.Version,
		SelfUpdate:        selfUpdate,
		// The follower's own accounting of what Hubble told it it lost, which
		// is what the ingest signal and the ingest screen are made of. Note
		// that the counts are the *local* replica's: the follower runs on the
		// leader alone, so a replica that is not the leader reports no loss
		// because it did no following — which is why the screen says which
		// window the counts cover rather than presenting them as a total.
		Flows: flowCollector,
		// The evaluation loop, for one read: what its most recent round saw
		// about the conditions that are open. An alert's durable row is the
		// record of the instant it fired, which is what a history should be
		// and not what the alerts screen is asking — so the words on an open
		// row come from here. This replica runs the loop only while it holds
		// the lease; a replica that does not answers nothing, and every open
		// row then carries the reading it opened with and says so.
		Detection: evaluation,
	}); err != nil {
		setupLog.Error(err, "unable to add the api server to manager")
		os.Exit(1)
	}

	// The usage collector samples what only the API server knows about the
	// platform's workloads — restarts, OOM kills, limits, replica counts — and
	// exports it to the node collector over OTLP, where it lands beside the
	// CPU and memory the kubelet reports. It idles until the Kitchen object
	// names an endpoint, so it too is added unconditionally.
	if err := mgr.Add(&usage.Collector{
		Client: mgr.GetClient(),
		// Pods are read uncached for the same reason the API's introspection
		// endpoints read them uncached: a warm informer over every pod in the
		// cluster is a high price for a question asked on a timer.
		Reader: mgr.GetAPIReader(),
	}); err != nil {
		setupLog.Error(err, "unable to add the usage collector to manager")
		os.Exit(1)
	}

	// The continuous re-evaluation pass: every currently-deployed release,
	// matched against a current vulnerability database on an interval and
	// re-judged against its environment's own bar. It is leader-elected and
	// idles until the Kitchen object turns it on and names a scanner, so it
	// is added unconditionally like the collectors above.
	if err := mgr.Add(&controller.RescanSweeper{
		Client:        mgr.GetClient(),
		Audit:         auditor,
		Activity:      recorder,
		OperatorImage: qualityGateImage,
	}); err != nil {
		setupLog.Error(err, "unable to add the rescan sweep to manager")
		os.Exit(1)
	}

	// The digest poll: what corresponds to a push, for a project whose
	// software this platform did not build. A manifest HEAD per watched
	// reference per interval, and the acquisition a moved tag produces.
	// Leader-elected, and it idles on an installation with no vendored
	// project, so it is added unconditionally like the sweeps around it.
	if err := mgr.Add(&controller.ImagePollSweeper{
		Client: mgr.GetClient(),
		Audit:  auditor,
	}); err != nil {
		setupLog.Error(err, "unable to add the image poll to manager")
		os.Exit(1)
	}

	// The registry prune pass: what the bundled registry keeps is what a
	// Release or an unfinished build references, plus each repository's
	// current cache and the evidence attached to what is kept, and every
	// other tag is removed so the registry's collector can reclaim it. It
	// lists through the uncached reader, because a pass that saw fewer
	// Releases than exist would remove images that are needed. Leader-elected,
	// and it idles on an installation with no bundled registry.
	if err := mgr.Add(&controller.RegistryPruner{
		Client:   mgr.GetClient(),
		Reader:   mgr.GetAPIReader(),
		Audit:    auditor,
		Activity: recorder,
		API:      registryclient.Factory(registryAccounts),
	}); err != nil {
		setupLog.Error(err, "unable to add the registry prune pass to manager")
		os.Exit(1)
	}

	// The registry's volume keeper (#650) is a sidecar in the registry's pod
	// with no credential of its own; this asks it what it knows — the
	// reserve, the collector's outcomes, the largest repositories — and
	// records it on the singleton. Leader-elected, and it idles on an
	// installation with no bundled registry.
	if err := mgr.Add(&controller.RegistryKeeperWatcher{Client: mgr.GetClient()}); err != nil {
		setupLog.Error(err, "unable to add the registry keeper watcher to manager")
		os.Exit(1)
	}

	// The preview pause sweep (#656): a preview nothing has been deployed to
	// for `spec.previews.pauseAfter` is paused, so that it stops running and
	// stops pinning its release. Leader-elected, and it idles when the
	// setting is 0s, so it is added unconditionally like the poll above.
	if err := mgr.Add(&controller.PreviewPauseSweeper{
		Client:   mgr.GetClient(),
		Audit:    auditor,
		Activity: recorder,
	}); err != nil {
		setupLog.Error(err, "unable to add the preview pause sweep to manager")
		os.Exit(1)
	}

	// The access sweep: the recertification cadence, the orphaned-identity
	// survey, and the watch for writes to Kitchen's own objects that no
	// reconcile made. Leader-elected, and it idles until the Kitchen object
	// turns it on, so it is added unconditionally like the collectors above.
	if err := mgr.Add(&controller.AccessSweeper{
		Client:    mgr.GetClient(),
		Audit:     auditor,
		Namespace: operatorNamespace,
	}); err != nil {
		setupLog.Error(err, "unable to add the access sweep to manager")
		os.Exit(1)
	}

	// The retention sweep: once a day, what every telemetry class actually
	// holds, measured against the horizon its own configuration puts there
	// and recorded in the audit log. Enforcement is the store's TTL and would
	// go on without this; what this produces is the evidence that expiry
	// happened. Leader-elected, and it idles with a message on an
	// installation that has no store.
	if err := mgr.Add(&controller.RetentionSweeper{
		Client: mgr.GetClient(),
		Audit:  auditor,
	}); err != nil {
		setupLog.Error(err, "unable to add the retention sweep to manager")
		os.Exit(1)
	}

	// The evaluation loop, built above where the API server could be handed
	// it, and added here where it has always been added: it is leader-elected
	// and the manager starts what it is given in the order it is given it.
	if err := mgr.Add(evaluation); err != nil {
		setupLog.Error(err, "unable to add the signal evaluation loop to manager")
		os.Exit(1)
	}

	// The event recorder keeps the cluster's Warning events, which the API
	// server expires about an hour after they happen — turning the operator's
	// existing watch into the history the Events screen and the crash report
	// read. It idles until the Kitchen object names a store, so it too is
	// added unconditionally.
	if err := mgr.Add(&k8sevents.Recorder{
		// The cached client, unlike the two collectors above: the recorder's
		// watch is the event informer, and it resolves an event's project by
		// reading the object the event is about rather than on a timer.
		Client: mgr.GetClient(),
	}); err != nil {
		setupLog.Error(err, "unable to add the event recorder to manager")
		os.Exit(1)
	}

	if metricsCertWatcher != nil {
		setupLog.Info("Adding metrics certificate watcher to manager")
		if err := mgr.Add(metricsCertWatcher); err != nil {
			setupLog.Error(err, "unable to add metrics certificate watcher to manager")
			os.Exit(1)
		}
	}

	if webhookCertWatcher != nil {
		setupLog.Info("Adding webhook certificate watcher to manager")
		if err := mgr.Add(webhookCertWatcher); err != nil {
			setupLog.Error(err, "unable to add webhook certificate watcher to manager")
			os.Exit(1)
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

// splitList reads a comma-separated flag, ignoring the empty entries a
// generated command line tends to produce.
func splitList(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// addonPermitted is the permitted set as the API takes it: a lookup by entry,
// so a screen can answer "could this platform install that" without holding
// the installer's configuration.
func addonPermitted(installs controller.AddonInstalls) map[string]bool {
	permitted := map[string]bool{}
	for _, id := range installs.Permitted() {
		permitted[id] = true
	}
	return permitted
}
