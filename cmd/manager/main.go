// Command manager runs the 3po controllers for ProxyServer and ProxyUser.
package main

import (
	"flag"
	"log/slog"
	"os"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/abihf/3po/api/v1alpha1"
	"github.com/abihf/3po/internal/controller"
)

func main() {
	var metricsAddr, probeAddr, clusterDomain string
	var leaderElect bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "address for the metrics endpoint; \"0\" disables it")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "address for the health and readiness probes")
	flag.BoolVar(&leaderElect, "leader-elect", false, "enable leader election (needs coordination.k8s.io leases)")
	flag.StringVar(&clusterDomain, "cluster-domain", "cluster.local", "cluster DNS domain used in proxy URLs")
	flag.Parse()

	logf.SetLogger(logr.FromSlogHandler(slog.NewJSONHandler(os.Stdout, nil)))
	log := logf.Log.WithName("setup")

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "3po.labhf.dev",
		// Secrets are always read directly from the API server: no cluster-wide Secret cache or informer.
		Client: client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
	})
	if err != nil {
		log.Error(err, "create manager")
		os.Exit(1)
	}

	if err := controller.Setup(mgr, clusterDomain); err != nil {
		log.Error(err, "set up controllers")
		os.Exit(1)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		log.Error(err, "add healthz check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		log.Error(err, "add readyz check")
		os.Exit(1)
	}

	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		log.Error(err, "run manager")
		os.Exit(1)
	}
}
