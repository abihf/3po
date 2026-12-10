package controller

import (
	"bytes"
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/abihf/3po/api/v1alpha1"
	"github.com/abihf/3po/internal/proxyconfig"
)

// ensureRevision creates the immutable config Secret for rev, or verifies that an existing one is ours,
// immutable and holds exactly cfg. It never overwrites or adopts a Secret.
func (r *ProxyServerReconciler) ensureRevision(ctx context.Context, srv *v1alpha1.ProxyServer, name string, cfg []byte) error {
	var s corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Namespace: srv.Namespace, Name: name}, &s)
	if apierrors.IsNotFound(err) {
		immutable := true
		s = corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:            name,
				Namespace:       srv.Namespace,
				Labels:          serverLabels(srv),
				OwnerReferences: []metav1.OwnerReference{ownerRef(srv, "ProxyServer")},
			},
			Type:      corev1.SecretTypeOpaque,
			Immutable: &immutable,
			Data:      map[string][]byte{configKey: cfg},
		}
		return r.Create(ctx, &s)
	}
	if err != nil {
		return err
	}
	if !controlledBy(&s, srv) || s.Immutable == nil || !*s.Immutable || !bytes.Equal(s.Data[configKey], cfg) {
		return fmt.Errorf("secret %s exists but is not an unchanged immutable revision of this ProxyServer", name)
	}
	return nil
}

// ensureService keeps the ClusterIP Service at a stable name, mirroring the proxy port. It does not adopt a
// Service owned by something else.
func (r *ProxyServerReconciler) ensureService(ctx context.Context, srv *v1alpha1.ProxyServer) error {
	desired := corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:            runtimeName(srv.Name),
			Namespace:       srv.Namespace,
			Labels:          serverLabels(srv),
			OwnerReferences: []metav1.OwnerReference{ownerRef(srv, "ProxyServer")},
		},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeClusterIP,
			Selector: serverSelector(srv),
			Ports: []corev1.ServicePort{{
				Protocol: corev1.ProtocolTCP,
				Port:     srv.Spec.Port,
				// Named target port: an old pod keeps serving on its own port number after a port change.
				TargetPort: intstr.FromString("proxy"),
			}},
		},
	}
	var cur corev1.Service
	err := r.Get(ctx, client.ObjectKeyFromObject(&desired), &cur)
	if apierrors.IsNotFound(err) {
		return r.Create(ctx, &desired)
	}
	if err != nil {
		return err
	}
	if !controlledBy(&cur, srv) {
		return fmt.Errorf("service %s exists and is not owned by this ProxyServer", cur.Name)
	}
	cur.Labels = desired.Labels
	cur.Spec.Selector = desired.Spec.Selector
	cur.Spec.Ports = desired.Spec.Ports
	return r.Update(ctx, &cur)
}

// ensureDeployment applies the Deployment for revision rev. It returns the stored object so the caller can read
// the rollout state.
func (r *ProxyServerReconciler) ensureDeployment(ctx context.Context, srv *v1alpha1.ProxyServer, rev string) (*appsv1.Deployment, error) {
	desired := buildDeployment(srv, rev)
	var cur appsv1.Deployment
	err := r.Get(ctx, client.ObjectKeyFromObject(&desired), &cur)
	if apierrors.IsNotFound(err) {
		if err := r.Create(ctx, &desired); err != nil {
			return nil, err
		}
		return &desired, nil
	}
	if err != nil {
		return nil, err
	}
	if !controlledBy(&cur, srv) {
		return nil, fmt.Errorf("deployment %s exists and is not owned by this ProxyServer", cur.Name)
	}
	cur.Labels = desired.Labels
	cur.Spec = desired.Spec
	if err := r.Update(ctx, &cur); err != nil {
		return nil, err
	}
	return &cur, nil
}

// buildDeployment is the single-replica, rolling (maxUnavailable 0, maxSurge 1) 3proxy Deployment that mounts the
// revision Secret read-only. Its selector is unique to the ProxyServer UID.
func buildDeployment(srv *v1alpha1.ProxyServer, rev string) appsv1.Deployment {
	name := runtimeName(srv.Name)
	// The spec is validated by the renderer before this is called, so the TZ conversion cannot fail here.
	tz, _ := proxyconfig.POSIXTimezone(srv.Spec.Timezone)

	replicas := int32(1)
	history := int32(revisionHistoryLimit)
	maxUnavailable := intstr.FromInt32(0)
	maxSurge := intstr.FromInt32(1)
	runAsNonRoot := true
	noEscalation := false
	readOnly := true
	uid := int64(runtimeUser)
	port := srv.Spec.Port

	return appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       srv.Namespace,
			Labels:          serverLabels(srv),
			OwnerReferences: []metav1.OwnerReference{ownerRef(srv, "ProxyServer")},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas:             &replicas,
			RevisionHistoryLimit: &history,
			Selector:             &metav1.LabelSelector{MatchLabels: serverSelector(srv)},
			Strategy: appsv1.DeploymentStrategy{
				Type: appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{
					MaxUnavailable: &maxUnavailable,
					MaxSurge:       &maxSurge,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: serverLabels(srv)},
				Spec: corev1.PodSpec{
					AutomountServiceAccountToken: &noEscalation,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   &runAsNonRoot,
						RunAsUser:      &uid,
						RunAsGroup:     &uid,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Volumes: []corev1.Volume{{
						Name: "config",
						VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{SecretName: rev},
						},
					}},
					Containers: []corev1.Container{{
						Name:    "3proxy",
						Image:   proxyImage,
						Command: []string{"/bin/3proxy", configDir + "/" + configKey},
						Env:     []corev1.EnvVar{{Name: "TZ", Value: tz}},
						Ports:   []corev1.ContainerPort{{Name: "proxy", ContainerPort: port, Protocol: corev1.ProtocolTCP}},
						VolumeMounts: []corev1.VolumeMount{{
							Name:      "config",
							MountPath: configDir,
							ReadOnly:  readOnly,
						}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(port)}},
							PeriodSeconds: 5,
						},
						SecurityContext: &corev1.SecurityContext{
							RunAsNonRoot:             &runAsNonRoot,
							RunAsUser:                &uid,
							RunAsGroup:               &uid,
							AllowPrivilegeEscalation: &noEscalation,
							ReadOnlyRootFilesystem:   &readOnly,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
}

// rolloutCondition reports whether the Deployment runs rev everywhere. It is not a claim about user credentials.
func rolloutCondition(dep *appsv1.Deployment, rev string) metav1.Condition {
	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
			return cond(conditionRolloutComplete, false, "RolloutFailed", "rollout of "+rev+" exceeded its progress deadline")
		}
	}
	want := *dep.Spec.Replicas
	s := dep.Status
	if s.ObservedGeneration < dep.Generation || s.Replicas != want || s.UpdatedReplicas != want || s.AvailableReplicas != want {
		return cond(conditionRolloutComplete, false, "RolloutInProgress", "rolling out "+rev)
	}
	return cond(conditionRolloutComplete, true, "RolloutComplete", "revision "+rev+" is serving")
}

// prune deletes owned revision Secrets that no ReplicaSet of this Deployment, no pod and not the current revision
// references. It is called only after a completed rollout. It reports true only when a pod still references an
// obsolete revision: scaled-to-zero ReplicaSets keep their Secrets but do not need a shorter retry.
func (r *ProxyServerReconciler) prune(ctx context.Context, srv *v1alpha1.ProxyServer, dep *appsv1.Deployment, current string) (bool, error) {
	var secrets corev1.SecretList
	if err := r.Reader.List(ctx, &secrets, client.InNamespace(srv.Namespace), client.MatchingLabels(serverLabels(srv))); err != nil {
		return false, err
	}
	if len(secrets.Items) == 0 {
		return false, nil
	}

	rsUse := map[string]bool{}
	var sets appsv1.ReplicaSetList
	if err := r.Reader.List(ctx, &sets, client.InNamespace(srv.Namespace), client.MatchingLabels(serverSelector(srv))); err != nil {
		return false, err
	}
	for i := range sets.Items {
		if controlledBy(&sets.Items[i], dep) {
			markVolumes(rsUse, sets.Items[i].Spec.Template.Spec.Volumes)
		}
	}
	podUse := map[string]bool{}
	var pods corev1.PodList
	if err := r.Reader.List(ctx, &pods, client.InNamespace(srv.Namespace), client.MatchingLabels(serverSelector(srv))); err != nil {
		return false, err
	}
	for i := range pods.Items {
		markVolumes(podUse, pods.Items[i].Spec.Volumes)
	}

	blocked := false
	for i := range secrets.Items {
		s := &secrets.Items[i]
		if !controlledBy(s, srv) || s.Name == current {
			continue
		}
		if podUse[s.Name] {
			blocked = true
			continue
		}
		if rsUse[s.Name] {
			continue
		}
		if err := deleteExact(ctx, r.Client, s); err != nil {
			return blocked, err
		}
	}
	return blocked, nil
}

func markVolumes(set map[string]bool, volumes []corev1.Volume) {
	for _, v := range volumes {
		if v.Secret != nil {
			set[v.Secret.SecretName] = true
		}
	}
}
