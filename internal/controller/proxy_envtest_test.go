package controller

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/abihf/3po/api/v1alpha1"
)

const (
	nsServer   = "proxy"
	nsTeam     = "team-blue"
	nsOther    = "other"
	serverName = "edge"
	deployName = "proxy-edge" // runtimeName(serverName)
)

// TestProxyLifecycleEnvtest walks one ProxyServer through deny-all, same-namespace handoff, a rule edit, a foreign
// Secret, cross-namespace opt-in and revoke, and an immutability rejection. Envtest has no Deployment controller,
// kubelet or GC: the rollout is marked complete by hand to exercise pruning. No real rollout or GC is claimed.
func TestProxyLifecycleEnvtest(t *testing.T) {
	c := startEnvtest(t)
	ctx := context.Background()
	for _, ns := range []string{nsServer, nsTeam, nsOther} {
		mustCreate(t, c, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	}

	// Deny-all: explicit deny, immutable owned revision mounted by the Deployment, named Service port.
	srv := &v1alpha1.ProxyServer{
		ObjectMeta: metav1.ObjectMeta{Name: serverName, Namespace: nsServer},
		Spec:       v1alpha1.ProxyServerSpec{NServers: []string{"10.96.0.10"}},
	}
	mustCreate(t, c, srv)
	rev0, _ := waitRevision(t, c, "", func(cfg string) error {
		if !hasLine(cfg, "deny *") || !hasLine(cfg, "proxy -4 -a -p3128") {
			return fmt.Errorf("config lacks deny * or the defaulted port 3128")
		}
		for _, l := range lines(cfg) {
			if strings.HasPrefix(l, "users ") || strings.HasPrefix(l, "allow ") {
				return fmt.Errorf("initial config grants access")
			}
		}
		return nil
	})
	var rs corev1.Secret
	mustGet(t, c, nsServer, rev0, &rs)
	if rs.Immutable == nil || !*rs.Immutable || metav1.GetControllerOf(&rs).UID != srv.UID {
		t.Errorf("revision Secret is not an immutable Secret owned by the ProxyServer")
	}
	var svc corev1.Service
	mustGet(t, c, nsServer, deployName, &svc)
	if len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != 3128 || svc.Spec.Ports[0].TargetPort != intstr.FromString("proxy") {
		t.Errorf("Service ports = %+v, want 3128 with named targetPort proxy", svc.Spec.Ports)
	}

	// Same-namespace handoff: event-driven, with the credential keys, proxy URL and rule rendered.
	allow := v1alpha1.ProxyUserAllow{
		Targets: []string{"*.example.test", "192.0.2.0/24"}, Ports: []string{"443", "8443-8445"},
		Operations: []string{"HTTP_CONNECT"}, Weekdays: []string{"1-5"}, TimePeriods: []string{"09:00:00-17:00:00"},
	}
	alice := newUser("alice", nsServer, "alice-proxy", allow)
	created := time.Now()
	mustCreate(t, c, alice)
	var cred corev1.Secret
	eventually(t, "alice credential Secret", func() error {
		return c.Get(ctx, client.ObjectKey{Namespace: nsServer, Name: "alice-proxy"}, &cred)
	})
	if owner := metav1.GetControllerOf(&cred); owner == nil || owner.Kind != "ProxyUser" || owner.UID != alice.UID {
		t.Fatalf("alice-proxy is not controlled by the ProxyUser")
	}
	if len(cred.Data) != 4 || cred.Data["username"] != nil || cred.Data["password"] != nil {
		t.Errorf("credential Secret has %d keys; want only the four proxy URL keys", len(cred.Data))
	}
	pw, ok := proxyURLPassword(cred.Data["http_proxy"], "alice")
	if !ok {
		t.Fatalf("http_proxy does not carry a valid alice password")
	}
	// The error is dropped on purpose: url.Parse errors quote the raw URL, which holds the password.
	u, err := url.Parse(string(cred.Data["http_proxy"]))
	if err != nil || u.Scheme != "http" || u.Host != "proxy-edge.proxy.svc.cluster.local:3128" || u.User.Username() != "alice" {
		t.Errorf("http_proxy is not an alice URL on the in-cluster Service")
	}
	for _, k := range []string{"https_proxy", "HTTP_PROXY", "HTTPS_PROXY"} {
		if string(cred.Data[k]) != string(cred.Data["http_proxy"]) {
			t.Errorf("%s differs from http_proxy", k)
		}
	}

	wantAllow := "allow alice * *.example.test,192.0.2.0/24 443,8443-8445 HTTP_CONNECT 1-5 09:00:00-17:00:00"
	rev1, _ := waitRevision(t, c, rev0, func(cfg string) error {
		if userPassword(cfg, "alice") != pw || !hasLine(cfg, wantAllow) || lineIndex(cfg, wantAllow) > lineIndex(cfg, "deny *") {
			return fmt.Errorf("config lacks alice's issued line before deny *")
		}
		return nil
	})
	t.Logf("alice reached the mounted config in %s (resync %s)", time.Since(created).Round(time.Millisecond), resyncPeriod)

	// Rule edit: the credential is kept and the mounted revision changes.
	eventually(t, "edit alice ports", func() error {
		var cur v1alpha1.ProxyUser
		if err := c.Get(ctx, client.ObjectKeyFromObject(alice), &cur); err != nil {
			return err
		}
		cur.Spec.Allow[0].Ports = []string{"443"}
		return c.Update(ctx, &cur)
	})
	rev2, _ := waitRevision(t, c, rev1, func(cfg string) error {
		if !hasLine(cfg, "allow alice * *.example.test,192.0.2.0/24 443 HTTP_CONNECT 1-5 09:00:00-17:00:00") {
			return fmt.Errorf("edited allow line not rendered")
		}
		return nil
	})
	mustGet(t, c, nsServer, "alice-proxy", &cred)
	if got, _ := proxyURLPassword(cred.Data["http_proxy"], "alice"); got != pw {
		t.Errorf("credential password changed after a rule edit")
	}

	// Foreign Secret: a pre-existing unowned Secret with the requested name is never adopted.
	foreignURL := "http://bob:" + strings.Repeat("F", 32) + "@elsewhere.example:3128"
	mustCreate(t, c, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "bob-proxy", Namespace: nsServer},
		Data:       map[string][]byte{"http_proxy": []byte(foreignURL)},
	})
	mustCreate(t, c, newUser("bob", nsServer, "bob-proxy", v1alpha1.ProxyUserAllow{Targets: []string{"*"}, Ports: []string{"*"}}))
	eventually(t, "bob SecretConflict", func() error {
		return userCondition(c, nsServer, "bob", metav1.ConditionFalse, "SecretConflict")
	})
	var foreign corev1.Secret
	mustGet(t, c, nsServer, "bob-proxy", &foreign)
	if len(foreign.OwnerReferences) != 0 || string(foreign.Data["http_proxy"]) != foreignURL || len(foreign.Data) != 1 {
		t.Errorf("foreign Secret was modified")
	}

	// Cross-namespace: nothing until team-* is opted in; then issued; revoke removes config and Secret.
	carol := newUser("carol", nsTeam, "carol-proxy", v1alpha1.ProxyUserAllow{Targets: []string{"example.test"}, Ports: []string{"443"}})
	carol.Spec.ServerRef = v1alpha1.ProxyServerReference{Name: serverName, Namespace: nsServer}
	mustCreate(t, c, carol)
	eventually(t, "carol NamespaceNotAllowed", func() error {
		return userCondition(c, nsTeam, "carol", metav1.ConditionFalse, "NamespaceNotAllowed")
	})
	if err := c.Get(ctx, client.ObjectKey{Namespace: nsTeam, Name: "carol-proxy"}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("carol got a credential before opt-in (err %v)", err)
	}

	setGlobs(t, c, []string{"team-*"})
	var cs corev1.Secret
	eventually(t, "carol credential after opt-in", func() error {
		return c.Get(ctx, client.ObjectKey{Namespace: nsTeam, Name: "carol-proxy"}, &cs)
	})
	carolPW, ok := proxyURLPassword(cs.Data["http_proxy"], "carol")
	if !ok {
		t.Fatalf("carol's http_proxy does not carry a valid password")
	}
	rev3, _ := waitRevision(t, c, rev2, func(cfg string) error {
		if userPassword(cfg, "carol") != carolPW || !hasLine(cfg, "allow carol * example.test 443 HTTP,HTTPS * *") {
			return fmt.Errorf("config lacks carol's issued line")
		}
		return nil
	})

	setGlobs(t, c, nil)
	eventually(t, "carol credential removed", func() error {
		err := c.Get(ctx, client.ObjectKey{Namespace: nsTeam, Name: "carol-proxy"}, &corev1.Secret{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("carol-proxy still present (err %v)", err)
	})
	current, _ := waitRevision(t, c, rev3, func(cfg string) error {
		if userPassword(cfg, "carol") != "" || userPassword(cfg, "alice") != pw {
			return fmt.Errorf("config does not drop carol and keep alice")
		}
		return nil
	})

	// Prune: report the rollout complete by hand; only the current revision may remain.
	eventually(t, "mark Deployment rollout complete", func() error {
		var d appsv1.Deployment
		if err := c.Get(ctx, client.ObjectKey{Namespace: nsServer, Name: deployName}, &d); err != nil {
			return err
		}
		d.Status = appsv1.DeploymentStatus{
			ObservedGeneration: d.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1,
			Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"}},
		}
		return c.Status().Update(ctx, &d)
	})
	eventually(t, "only the current revision remains", func() error {
		var list corev1.SecretList
		if err := c.List(ctx, &list, client.InNamespace(nsServer), client.MatchingLabels(serverLabels(srv))); err != nil {
			return err
		}
		if len(list.Items) != 1 || list.Items[0].Name != current {
			return fmt.Errorf("%d revision Secret(s) remain, want only the current one", len(list.Items))
		}
		return nil
	})

	// Migration: a legacy six-key Secret becomes four URL keys on a policy-neutral reconcile. The legacy password
	// differs on purpose, so the canonical URL password must win. The ProxyUser has no Secret watch, so a
	// ProxyServer generation bump (a glob matching no namespace) is what triggers the reconcile.
	var before corev1.Secret
	mustGet(t, c, nsServer, "alice-proxy", &before)
	beforeURL, beforeUID := string(before.Data["http_proxy"]), before.UID
	eventually(t, "add legacy keys to alice-proxy", func() error {
		var s corev1.Secret
		if err := c.Get(ctx, client.ObjectKeyFromObject(&before), &s); err != nil {
			return err
		}
		s.Data["username"] = []byte("alice")
		s.Data["password"] = []byte(strings.Repeat("L", 32))
		return c.Update(ctx, &s)
	})
	setGlobs(t, c, []string{"ghost-*"})
	eventually(t, "alice-proxy migrated to four URL keys", func() error {
		var s corev1.Secret
		if err := c.Get(ctx, client.ObjectKeyFromObject(&before), &s); err != nil {
			return err
		}
		if len(s.Data) != 4 || s.Data["username"] != nil || s.Data["password"] != nil {
			return fmt.Errorf("alice-proxy has %d keys; standalone keys not removed yet", len(s.Data))
		}
		if string(s.Data["http_proxy"]) != beforeURL {
			return fmt.Errorf("alice-proxy http_proxy changed during migration")
		}
		if s.UID != beforeUID {
			return fmt.Errorf("alice-proxy was replaced during migration")
		}
		return nil
	})
	eventually(t, "ProxyServer observes the policy-neutral edit", func() error {
		var s v1alpha1.ProxyServer
		if err := c.Get(ctx, client.ObjectKey{Namespace: nsServer, Name: serverName}, &s); err != nil {
			return err
		}
		if s.Status.ObservedGeneration != s.Generation {
			return fmt.Errorf("generation %d not observed yet", s.Generation)
		}
		return nil
	})
	revNow, cfgNow, err := currentRevision(c)
	if err != nil || revNow != current {
		t.Errorf("runtime revision after a policy-neutral reconcile: %s (err %v), want %s", revNow, err, current)
	}
	mustGet(t, c, nsServer, "alice-proxy", &before)
	if got, _ := proxyURLPassword(before.Data["http_proxy"], "alice"); got != pw || userPassword(cfgNow, "alice") != pw {
		t.Errorf("alice's password changed during migration")
	}
	if before.UID != beforeUID {
		t.Errorf("alice-proxy UID changed during migration")
	}

	// Schema immutability: username cannot be renamed on an existing ProxyUser.
	var renamed v1alpha1.ProxyUser
	mustGet(t, c, nsServer, "alice", &renamed)
	renamed.Spec.Username = "alice-renamed"
	if err := c.Update(ctx, &renamed); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("renaming username: err = %v, want an immutable rejection", err)
	}
}

func newUser(name, ns, secretName string, allow ...v1alpha1.ProxyUserAllow) *v1alpha1.ProxyUser {
	return &v1alpha1.ProxyUser{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: v1alpha1.ProxyUserSpec{
			ServerRef: v1alpha1.ProxyServerReference{Name: serverName}, Username: name, SecretName: secretName, Allow: allow,
		},
	}
}

// setGlobs replaces allowedUserNamespaces on the edge ProxyServer, retrying on conflict.
func setGlobs(t *testing.T, c client.Client, globs []string) {
	t.Helper()
	eventually(t, fmt.Sprintf("allowedUserNamespaces=%v", globs), func() error {
		var s v1alpha1.ProxyServer
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: nsServer, Name: serverName}, &s); err != nil {
			return err
		}
		s.Spec.AllowedUserNamespaces = globs
		return c.Update(context.Background(), &s)
	})
}

func mustGet(t *testing.T, c client.Client, ns, name string, obj client.Object) {
	t.Helper()
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, obj); err != nil {
		t.Fatalf("get %T %s/%s: %v", obj, ns, name, err)
	}
}

// currentRevision returns the config Secret the edge Deployment mounts and its config. The name must be the
// content hash, so an overwritten revision fails here.
func currentRevision(c client.Client) (string, string, error) {
	var d appsv1.Deployment
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: nsServer, Name: deployName}, &d); err != nil {
		return "", "", err
	}
	for _, v := range d.Spec.Template.Spec.Volumes {
		if v.Name != "config" || v.Secret == nil {
			continue
		}
		var s corev1.Secret
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: nsServer, Name: v.Secret.SecretName}, &s); err != nil {
			return "", "", err
		}
		if want := revisionName(serverName, s.Data[configKey]); s.Name != want {
			return "", "", fmt.Errorf("revision %s is not the content hash %s", s.Name, want)
		}
		return s.Name, string(s.Data[configKey]), nil
	}
	return "", "", fmt.Errorf("Deployment %s has no config volume", deployName)
}

// waitRevision waits until the mounted revision differs from changedFrom and check accepts its config.
func waitRevision(t *testing.T, c client.Client, changedFrom string, check func(cfg string) error) (string, string) {
	t.Helper()
	var name, cfg string
	eventually(t, "mounted revision to change and match the policy", func() error {
		rev, data, err := currentRevision(c)
		if err != nil {
			return err
		}
		if rev == changedFrom {
			return fmt.Errorf("still mounting %s", rev)
		}
		if err := check(data); err != nil {
			return err
		}
		name, cfg = rev, data
		return nil
	})
	return name, cfg
}

func userCondition(c client.Client, ns, name string, status metav1.ConditionStatus, reason string) error {
	var u v1alpha1.ProxyUser
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, &u); err != nil {
		return err
	}
	cnd := meta.FindStatusCondition(u.Status.Conditions, "CredentialReady")
	if cnd == nil || cnd.Status != status || cnd.Reason != reason {
		return fmt.Errorf("%s CredentialReady is not %s/%s", name, status, reason)
	}
	return nil
}

func lines(cfg string) []string { return strings.Split(cfg, "\n") }

func lineIndex(cfg, line string) int {
	for i, l := range lines(cfg) {
		if l == line {
			return i
		}
	}
	return -1
}

func hasLine(cfg, line string) bool { return lineIndex(cfg, line) >= 0 }

// userPassword returns the password on user's users line, or "" when the user is absent.
func userPassword(cfg, user string) string {
	for _, l := range lines(cfg) {
		if pw, ok := strings.CutPrefix(l, "users "+user+":CL:"); ok {
			return pw
		}
	}
	return ""
}
