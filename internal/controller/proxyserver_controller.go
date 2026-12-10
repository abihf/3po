package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/abihf/3po/api/v1alpha1"
	"github.com/abihf/3po/internal/proxyconfig"
)

const (
	conditionRolloutComplete  = "RolloutComplete"
	conditionCredentialsReady = "CredentialsReady"
	// maxConfigBytes is the ceiling for a rendered config, below the 1 MiB Secret limit with room for metadata.
	maxConfigBytes = 900 * 1024
	// maxListedExclusions bounds the excluded users named in status; the rest are counted.
	maxListedExclusions = 5
)

// ProxyServerReconciler renders the policy from the users that reference it and rolls it out. Users are read
// directly from ProxyUser and their Secrets; a user contributes only when every check passes.
type ProxyServerReconciler struct {
	client.Client
	// Reader lists Pods, ReplicaSets and runtime Secrets directly, without a cache.
	Reader client.Reader
}

func (r *ProxyServerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var srv v1alpha1.ProxyServer
	if err := r.Get(ctx, req.NamespacedName, &srv); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !srv.DeletionTimestamp.IsZero() {
		// Owned runtime objects are removed by garbage collection.
		return ctrl.Result{}, nil
	}

	orig := srv.Status.DeepCopy()
	res, err := r.reconcileRuntime(ctx, &srv)
	if err != nil {
		meta.SetStatusCondition(&srv.Status.Conditions, cond(conditionRolloutComplete, false, "ReconcileError",
			"reconcile failed, so the previously applied policy may still be serving: "+err.Error()))
	}
	srv.Status.ObservedGeneration = srv.Generation
	if !equality.Semantic.DeepEqual(*orig, srv.Status) {
		if uerr := r.Status().Update(ctx, &srv); uerr != nil && err == nil {
			return ctrl.Result{}, uerr
		}
	}
	return res, err
}

func (r *ProxyServerReconciler) reconcileRuntime(ctx context.Context, srv *v1alpha1.ProxyServer) (ctrl.Result, error) {
	d, err := r.desiredUsers(ctx, srv)
	if err != nil {
		return ctrl.Result{}, err
	}

	res, err := proxyconfig.Render(srv.Spec, d.list)
	if err != nil {
		// Keep the previous runtime: a broken spec must not roll out an empty or partial policy.
		meta.SetStatusCondition(&srv.Status.Conditions, cond(conditionRolloutComplete, false, "InvalidSpec",
			"server spec cannot be rendered, so the previously applied policy may still be serving: "+err.Error()))
		meta.SetStatusCondition(&srv.Status.Conditions, credentialsCondition(d.excluded))
		return ctrl.Result{RequeueAfter: resyncPeriod}, nil
	}
	for _, e := range res.Excluded {
		d.excluded = append(d.excluded, fmt.Sprintf("%s: %v", d.keyOf[e.Username], e.Err))
	}
	meta.SetStatusCondition(&srv.Status.Conditions, credentialsCondition(d.excluded))

	// Too large to store safely: fail closed with a deny-all config, and never report it as the policy.
	cfg := res.Config
	tooLarge := len(cfg) > maxConfigBytes
	if tooLarge {
		deny, err := proxyconfig.Render(srv.Spec, nil)
		if err != nil {
			return ctrl.Result{}, err
		}
		cfg = deny.Config
	}

	rev := revisionName(srv.Name, cfg)
	if err := r.ensureRevision(ctx, srv, rev, cfg); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.ensureService(ctx, srv); err != nil {
		return ctrl.Result{}, err
	}
	dep, err := r.ensureDeployment(ctx, srv, rev)
	if err != nil {
		return ctrl.Result{}, err
	}

	state := rolloutCondition(dep, rev)
	rollout := state
	if tooLarge {
		rollout = cond(conditionRolloutComplete, false, "ConfigTooLarge",
			fmt.Sprintf("rendered config exceeds %d bytes; serving or rolling out a deny-all fallback, policy not applied", maxConfigBytes))
	}
	meta.SetStatusCondition(&srv.Status.Conditions, rollout)

	result := ctrl.Result{RequeueAfter: resyncPeriod}
	if state.Status == metav1.ConditionTrue {
		blocked, err := r.prune(ctx, srv, dep, rev)
		if err != nil {
			return ctrl.Result{}, err
		}
		if blocked {
			result.RequeueAfter = shortRetry
		}
	}
	logf.FromContext(ctx).V(1).Info("reconciled", "revision", rev, "rollout", state.Status)
	return result, nil
}

// desiredUsers collects the users that may appear in the config, with their passwords. Users with a duplicate
// username are excluded before their Secrets are read.
type desiredUsers struct {
	list  []proxyconfig.User
	keyOf map[string]string // username to "namespace/name" for users in list
	// excluded lists "namespace/name: reason" for every eligible user that has a rule but is left out.
	excluded []string
}

func (r *ProxyServerReconciler) desiredUsers(ctx context.Context, srv *v1alpha1.ProxyServer) (desiredUsers, error) {
	d := desiredUsers{keyOf: map[string]string{}}
	var users v1alpha1.ProxyUserList
	if err := r.List(ctx, &users, client.MatchingFields{serverIndex: serverKey(srv.Namespace, srv.Name)}); err != nil {
		return d, err
	}

	var eligible []*v1alpha1.ProxyUser
	counts := map[string]int{}
	for i := range users.Items {
		u := &users.Items[i]
		if !u.DeletionTimestamp.IsZero() {
			continue
		}
		ok, err := proxyconfig.NamespaceAuthorized(srv.Namespace, srv.Spec.AllowedUserNamespaces, u.Namespace)
		if err != nil {
			// A malformed pattern excludes only the affected user, so the rest of the policy still renders.
			d.excluded = append(d.excluded, serverKey(u.Namespace, u.Name)+": invalid allowedUserNamespaces pattern")
			continue
		}
		if !ok {
			continue
		}
		eligible = append(eligible, u)
		counts[u.Spec.Username]++
	}

	for _, u := range eligible {
		key := serverKey(u.Namespace, u.Name)
		if counts[u.Spec.Username] > 1 {
			d.excluded = append(d.excluded, key+": duplicate username")
			continue
		}
		if len(u.Spec.Allow) == 0 {
			continue
		}
		password, reason := r.password(ctx, u)
		if reason != "" {
			d.excluded = append(d.excluded, key+": "+reason)
			continue
		}
		d.list = append(d.list, proxyconfig.User{Username: u.Spec.Username, Password: password, Allow: u.Spec.Allow})
		d.keyOf[u.Spec.Username] = key
	}
	return d, nil
}

// password reads a user's credential directly. It returns a reason, never secret data, when the credential
// is not usable. A read error affects only this user.
func (r *ProxyServerReconciler) password(ctx context.Context, u *v1alpha1.ProxyUser) (string, string) {
	var s corev1.Secret
	key := client.ObjectKey{Namespace: u.Namespace, Name: u.Spec.SecretName}
	if err := r.Get(ctx, key, &s); err != nil {
		if apierrors.IsNotFound(err) {
			return "", "credential not issued"
		}
		logf.FromContext(ctx).Error(err, "read credential Secret", "secret", key)
		return "", "credential unavailable"
	}
	if !controlledBy(&s, u) {
		return "", "credential not owned by ProxyUser"
	}
	password, ok := proxyURLPassword(s.Data["http_proxy"], u.Spec.Username)
	if !ok {
		return "", "credential invalid"
	}
	return password, ""
}

// credentialsCondition lists at most maxListedExclusions excluded users, sorted, and counts the rest.
func credentialsCondition(excluded []string) metav1.Condition {
	if len(excluded) == 0 {
		return cond(conditionCredentialsReady, true, "AllCredentialsReady", "every user with an allow rule is in the config")
	}
	sorted := slices.Clone(excluded)
	slices.Sort(sorted)
	shown := sorted
	if len(shown) > maxListedExclusions {
		shown = shown[:maxListedExclusions]
	}
	msg := fmt.Sprintf("%d user(s) left out of the config: %s", len(sorted), strings.Join(shown, "; "))
	if len(sorted) > len(shown) {
		msg += fmt.Sprintf("; and %d more", len(sorted)-len(shown))
	}
	return cond(conditionCredentialsReady, false, "UsersExcluded", msg)
}

// SetupWithManager registers the ProxyServer controller. It watches its owned Deployments and Services, and ProxyUsers
// in both directions through the effective server reference. ProxyUser status changes are not filtered: they carry
// the credential issuance state that the server reads.
func (r *ProxyServerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("proxyserver").
		For(&v1alpha1.ProxyServer{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Watches(&v1alpha1.ProxyUser{}, handler.EnqueueRequestsFromMapFunc(serverForUser)).
		Complete(r)
}

// serverForUser maps a ProxyUser to the ProxyServer it references.
func serverForUser(_ context.Context, o client.Object) []reconcile.Request {
	u, ok := o.(*v1alpha1.ProxyUser)
	if !ok {
		return nil
	}
	return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: u.ServerNamespace(), Name: u.Spec.ServerRef.Name}}}
}
