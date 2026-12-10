// Package controller reconciles ProxyUser credentials and ProxyServer runtime objects (Deployment, Service,
// immutable config Secret revisions) for the 3proxy.labhf.dev/v1alpha1 API.
package controller

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/abihf/3po/api/v1alpha1"
)

const (
	managedByLabel = "app.kubernetes.io/managed-by"
	managedByValue = "3po"
	// serverUIDLabel is the UID-affined selector for everything a ProxyServer owns.
	serverUIDLabel = "3proxy.labhf.dev/server-uid"
	// configKey is the 3proxy config file name inside the revision Secret and the mount.
	configKey  = "3proxy.cfg"
	configDir  = "/etc/3proxy"
	proxyImage = "docker.io/3proxy/3proxy:1.0.5@sha256:25e5f85dc5b5bb8ad2dea1d657ff8310071fec46e47dc43a59b60f3b1ca2143b"
	// runtimeUser is the non-root UID/GID of the 3proxy container.
	runtimeUser = 65532
	// resyncPeriod bounds how long credential drift can go unnoticed.
	resyncPeriod = 5 * time.Minute
	// shortRetry rechecks sooner after a conflict or while an old pod still runs a revision being pruned.
	shortRetry = 30 * time.Second
	// serverIndex indexes ProxyUsers by their effective server reference: "<namespace>/<name>".
	serverIndex = "spec.serverKey"
	// revisionHistoryLimit bounds the ReplicaSets, and so the revision Secrets, kept after a rollout.
	revisionHistoryLimit = 2
)

var passwordRe = regexp.MustCompile(`^[A-Za-z0-9_-]{32,128}$`)

// Setup indexes ProxyUsers by effective server reference and registers both reconcilers.
func Setup(mgr ctrl.Manager, clusterDomain string) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.ProxyUser{}, serverIndex,
		func(o client.Object) []string {
			u := o.(*v1alpha1.ProxyUser)
			return []string{serverKey(u.ServerNamespace(), u.Spec.ServerRef.Name)}
		}); err != nil {
		return fmt.Errorf("index ProxyUser by server: %w", err)
	}
	if err := (&ProxyUserReconciler{Client: mgr.GetClient(), ClusterDomain: clusterDomain}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up ProxyUser controller: %w", err)
	}
	if err := (&ProxyServerReconciler{Client: mgr.GetClient(), Reader: mgr.GetAPIReader()}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up ProxyServer controller: %w", err)
	}
	return nil
}

func serverKey(namespace, name string) string {
	return namespace + "/" + name
}

// runtimeName is the name of the Deployment and Service of a ProxyServer: "proxy-<name>". A name that does not
// fit a DNS-1035 label (too long, or containing dots) maps to "proxy-<first 12 hex of sha256(name)>".
func runtimeName(server string) string {
	n := "proxy-" + server
	if len(n) <= 63 && dns1035Label.MatchString(n) {
		return n
	}
	sum := sha256.Sum256([]byte(server))
	return "proxy-" + hex.EncodeToString(sum[:6])
}

var dns1035Label = regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`)

// revisionName names the immutable config Secret for a rendered config: "<runtimeName>-<first 12 hex of sha256(config)>".
func revisionName(server string, cfg []byte) string {
	sum := sha256.Sum256(cfg)
	return runtimeName(server) + "-" + hex.EncodeToString(sum[:6])
}

func serverSelector(srv *v1alpha1.ProxyServer) map[string]string {
	return map[string]string{serverUIDLabel: string(srv.UID)}
}

func serverLabels(srv *v1alpha1.ProxyServer) map[string]string {
	labels := serverSelector(srv)
	labels[managedByLabel] = managedByValue
	return labels
}

// ownerRef is a controller reference without blockOwnerDeletion, so no delete permission on the owner is needed.
func ownerRef(owner metav1.Object, kind string) metav1.OwnerReference {
	controller := true
	return metav1.OwnerReference{
		APIVersion: v1alpha1.GroupVersion.String(),
		Kind:       kind,
		Name:       owner.GetName(),
		UID:        owner.GetUID(),
		Controller: &controller,
	}
}

// controlledBy reports whether obj's controller reference points at owner's UID.
func controlledBy(obj, owner metav1.Object) bool {
	ref := metav1.GetControllerOf(obj)
	return ref != nil && ref.UID == owner.GetUID()
}

// deleteExact deletes obj only if it still has the UID that was read, so a same-name replacement is not removed.
func deleteExact(ctx context.Context, c client.Client, obj client.Object) error {
	uid := obj.GetUID()
	return client.IgnoreNotFound(c.Delete(ctx, obj, client.Preconditions{UID: &uid}))
}

func newPassword() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate password: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// credentialData is the user's Secret content: the same URL-escaped proxy URL, pointing at the in-cluster Service,
// under the four proxy environment variable names. The password lives only inside the URL.
func credentialData(u *v1alpha1.ProxyUser, srv *v1alpha1.ProxyServer, password, clusterDomain string) map[string][]byte {
	host := net.JoinHostPort(
		fmt.Sprintf("%s.%s.svc.%s", runtimeName(srv.Name), srv.Namespace, clusterDomain),
		strconv.Itoa(int(srv.Spec.Port)))
	proxyURL := []byte((&url.URL{Scheme: "http", User: url.UserPassword(u.Spec.Username, password), Host: host}).String())
	return map[string][]byte{
		"http_proxy":  proxyURL,
		"https_proxy": proxyURL,
		"HTTP_PROXY":  proxyURL,
		"HTTPS_PROXY": proxyURL,
	}
}

// proxyURLPassword returns the password of a canonical http_proxy URL issued for username. It reports false when
// the URL is missing or unusable, and never returns or logs the raw URL or the parse error, which may contain it.
func proxyURLPassword(raw []byte, username string) (string, bool) {
	u, err := url.Parse(string(raw))
	if err != nil || u.Scheme != "http" || u.Hostname() == "" || u.User == nil || u.User.Username() != username {
		return "", false
	}
	password, _ := u.User.Password()
	if !passwordRe.MatchString(password) {
		return "", false
	}
	return password, true
}

func cond(t string, ok bool, reason, msg string) metav1.Condition {
	status := metav1.ConditionFalse
	if ok {
		status = metav1.ConditionTrue
	}
	return metav1.Condition{Type: t, Status: status, Reason: reason, Message: msg}
}
