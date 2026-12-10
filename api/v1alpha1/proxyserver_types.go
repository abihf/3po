package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ProxyServerSpec configures one 3proxy deployment.
type ProxyServerSpec struct {
	// nserver lists the DNS resolver IP addresses the proxy uses (1 to 5, the 3proxy limit).
	// IPv6 resolver addresses are accepted, but the proxy runs with -4, so destinations are resolved
	// as IPv4 only: IPv6-literal targets may match an ACL without being reachable. Verify in cluster tests.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=5
	NServers []string `json:"nserver"`

	// port is the HTTP and CONNECT listening port inside the pod.
	// +kubebuilder:default=3128
	// +kubebuilder:validation:Minimum=1024
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`

	// logformat is the 3proxy log record format. It must start with L (local time) or G (UTC) and contain
	// printable ASCII except double quote, hash, dollar and backslash. Example: G%Y-%m-%dT%H:%M:%SZ %U %C %n:%q %E %I %O
	// +kubebuilder:default="L%t %C %U %N %n %E %I %O"
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[LG][\x20\x21\x25-\x5B\x5D-\x7E]{0,255}$`
	// +optional
	LogFormat string `json:"logformat,omitempty"`

	// nscache is the number of DNS records cached by the proxy.
	// +kubebuilder:default=65536
	// +kubebuilder:validation:Minimum=256
	// +optional
	NSCache int32 `json:"nscache,omitempty"`

	// maxconn is the maximum number of simultaneous connections per service.
	// +kubebuilder:default=100
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxConn int32 `json:"maxconn,omitempty"`

	// timezone is the fixed UTC offset used by ACL time periods: UTC or ±HH:MM from -12:00 to +14:00.
	// It never shifts for daylight saving. Example: +05:30.
	// +kubebuilder:default=UTC
	// +kubebuilder:validation:Pattern=`^(UTC|[+](0[0-9]|1[0-3]):[0-5][0-9]|[+]14:00|-(0[0-9]|1[01]):[0-5][0-9]|-12:00)$`
	// +optional
	Timezone string `json:"timezone,omitempty"`

	// allowedUserNamespaces lists namespace name globs (for example team-* or *) whose ProxyUser objects may use this server.
	// Namespaces of the same name always may.
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9*]([-a-z0-9*]*[a-z0-9*])?$`
	// +optional
	AllowedUserNamespaces []string `json:"allowedUserNamespaces,omitempty"`
}

// ProxyServerStatus reports the observed state of a ProxyServer.
type ProxyServerStatus struct {
	// observedGeneration is the spec generation the status was computed from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions describe the rollout state of the proxy.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ProxyServer is a namespaced 3proxy HTTP and HTTPS CONNECT proxy.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
type ProxyServer struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ProxyServerSpec   `json:"spec,omitempty"`
	Status ProxyServerStatus `json:"status,omitempty"`
}

// ProxyServerList contains a list of ProxyServer objects.
// +kubebuilder:object:root=true
type ProxyServerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ProxyServer `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ProxyServer{}, &ProxyServerList{})
}
