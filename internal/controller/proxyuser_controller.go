package controller

import (
	"bytes"
	"context"
	"maps"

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

const conditionCredentialReady = "CredentialReady"

// ProxyUserReconciler issues the credential Secret of a ProxyUser when its server accepts the user's namespace,
// and revokes it when that is no longer true. It never reads a password into status or logs.
type ProxyUserReconciler struct {
	client.Client
	ClusterDomain string
}

func (r *ProxyUserReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var u v1alpha1.ProxyUser
	if err := r.Get(ctx, req.NamespacedName, &u); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !u.DeletionTimestamp.IsZero() {
		// The credential Secret is owned by this ProxyUser and is removed by garbage collection.
		return ctrl.Result{}, nil
	}

	orig := u.Status.DeepCopy()
	c, err := r.issue(ctx, &u)
	if err != nil {
		return ctrl.Result{}, err
	}
	meta.SetStatusCondition(&u.Status.Conditions, c)
	u.Status.ObservedGeneration = u.Generation
	if !equality.Semantic.DeepEqual(*orig, u.Status) {
		if err := r.Status().Update(ctx, &u); err != nil {
			return ctrl.Result{}, err
		}
	}
	if c.Reason == "SecretConflict" {
		return ctrl.Result{RequeueAfter: shortRetry}, nil
	}
	return ctrl.Result{RequeueAfter: resyncPeriod}, nil
}

// issue makes the credential Secret match the policy: created or refreshed while authorized, deleted otherwise.
func (r *ProxyUserReconciler) issue(ctx context.Context, u *v1alpha1.ProxyUser) (metav1.Condition, error) {
	srv, reason, msg, err := r.authorize(ctx, u)
	if err != nil {
		return metav1.Condition{}, err
	}

	key := client.ObjectKey{Namespace: u.Namespace, Name: u.Spec.SecretName}
	var s corev1.Secret
	found := true
	if err := r.Get(ctx, key, &s); err != nil {
		if !apierrors.IsNotFound(err) {
			return metav1.Condition{}, err
		}
		found = false
	}

	if srv == nil {
		if found && controlledBy(&s, u) {
			if err := deleteExact(ctx, r.Client, &s); err != nil {
				return metav1.Condition{}, err
			}
		}
		return cond(conditionCredentialReady, false, reason, msg), nil
	}
	if found && !controlledBy(&s, u) {
		// Never take over a Secret another object owns, even one with the same name.
		return cond(conditionCredentialReady, false, "SecretConflict",
			"Secret "+key.Name+" exists and is not owned by this ProxyUser"), nil
	}
	if found && s.Type != corev1.SecretTypeOpaque {
		if err := deleteExact(ctx, r.Client, &s); err != nil {
			return metav1.Condition{}, err
		}
		found = false
	}

	// Keep a valid password from the URL stable across reconciles; generate one only when it is missing or malformed.
	password, ok := "", false
	if found {
		password, ok = proxyURLPassword(s.Data["http_proxy"], u.Spec.Username)
	}
	if !ok {
		if password, err = newPassword(); err != nil {
			return metav1.Condition{}, err
		}
	}
	data := credentialData(u, srv, password, r.ClusterDomain)

	switch {
	case !found:
		s = corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:            key.Name,
				Namespace:       key.Namespace,
				OwnerReferences: []metav1.OwnerReference{ownerRef(u, "ProxyUser")},
			},
			Type: corev1.SecretTypeOpaque,
			Data: data,
		}
		if err := r.Create(ctx, &s); err != nil {
			return metav1.Condition{}, err
		}
	case !maps.EqualFunc(s.Data, data, bytes.Equal):
		s.Data = data
		if err := r.Update(ctx, &s); err != nil {
			return metav1.Condition{}, err
		}
	}
	// The UID changes only when the Secret is replaced, so the status changes and the server re-reads it.
	return cond(conditionCredentialReady, true, "Issued", "credential Secret "+key.Name+" is current (uid "+string(s.UID)+")"), nil
}

// authorize returns the referenced ProxyServer when this user may hold a credential for it. Otherwise it returns
// nil with the reason.
func (r *ProxyUserReconciler) authorize(ctx context.Context, u *v1alpha1.ProxyUser) (*v1alpha1.ProxyServer, string, string, error) {
	var srv v1alpha1.ProxyServer
	err := r.Get(ctx, client.ObjectKey{Namespace: u.ServerNamespace(), Name: u.Spec.ServerRef.Name}, &srv)
	if apierrors.IsNotFound(err) {
		return nil, "ServerNotFound", "referenced ProxyServer does not exist", nil
	}
	if err != nil {
		return nil, "", "", err
	}
	if !srv.DeletionTimestamp.IsZero() {
		return nil, "ServerDeleting", "referenced ProxyServer is being deleted", nil
	}
	ok, err := proxyconfig.NamespaceAuthorized(srv.Namespace, srv.Spec.AllowedUserNamespaces, u.Namespace)
	if err != nil {
		return nil, "InvalidServerPolicy", "referenced ProxyServer has an invalid allowedUserNamespaces pattern", nil
	}
	if !ok {
		return nil, "NamespaceNotAllowed", "namespace is not allowed by the ProxyServer allowedUserNamespaces", nil
	}
	return &srv, "", "", nil
}

// usersForServer maps a ProxyServer event to the ProxyUsers that reference it.
func (r *ProxyUserReconciler) usersForServer(ctx context.Context, o client.Object) []reconcile.Request {
	var list v1alpha1.ProxyUserList
	if err := r.List(ctx, &list, client.MatchingFields{serverIndex: serverKey(o.GetNamespace(), o.GetName())}); err != nil {
		logf.FromContext(ctx).Error(err, "list ProxyUsers for ProxyServer", "server", client.ObjectKeyFromObject(o))
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return reqs
}

// SetupWithManager registers the ProxyUser controller. Status-only changes are filtered out so status writes do not loop.
func (r *ProxyUserReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("proxyuser").
		For(&v1alpha1.ProxyUser{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&v1alpha1.ProxyServer{}, handler.EnqueueRequestsFromMapFunc(r.usersForServer),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}
