package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ProxyServerReference names the ProxyServer a user authenticates against.
type ProxyServerReference struct {
	// name is the ProxyServer name (a DNS subdomain).
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`

	// namespace is the ProxyServer namespace (a DNS label). Defaults to the ProxyUser namespace when omitted.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +optional
	Namespace string `json:"namespace,omitempty"`
}

// ProxyUserAllow is one access rule. Every field in a rule must match; any matching rule grants access.
type ProxyUserAllow struct {
	// targets lists destinations, all in one list. Entries are exact DNS names (example.com), native
	// wildmasks with "*" leading and/or trailing the whole name (*.example.com, *example.com, www.*, *word*),
	// IPs (192.0.2.10), CIDRs (192.0.2.0/24) or inclusive IP ranges (192.0.2.1-192.0.2.20). Names are
	// lowercased and a trailing dot is dropped. *.example.com does not match the apex example.com.
	// A standalone "*" means any target and must be the only entry.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=253
	Targets []string `json:"targets"`

	// ports lists destination ports or inclusive ranges (443, 8443-8445). Values must be 1-65535 and ranges
	// ascending; this is checked when the config is rendered. A standalone "*" means any port and must be the only entry.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:items:Pattern=`^[0-9*-]{1,11}$`
	Ports []string `json:"ports"`

	// operations limits the HTTP operations allowed, for example HTTP_CONNECT for CONNECT tunnels or HTTP for
	// plain forwarding. Omitted allows HTTP forwarding and HTTPS CONNECT (HTTP,HTTPS). An empty list is rejected.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:items:Enum=HTTP_GET;HTTP_PUT;HTTP_POST;HTTP_HEAD;HTTP_CONNECT;HTTP_OTHER;HTTP;HTTPS
	// +optional
	Operations []string `json:"operations,omitempty"`

	// weekdays lists day numbers or inclusive ranges, for example ["1-5"]; 0 or 7 is Sunday. Omitted means any
	// day. An empty list is rejected.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:items:Pattern=`^[0-7]([-][0-7])?$`
	// +optional
	Weekdays []string `json:"weekdays,omitempty"`

	// timePeriods lists same-day HH:MM:SS-HH:MM:SS windows in the server's fixed offset, for example
	// ["09:00:00-17:00:00"]. The start is inclusive and the end is exclusive, so 09:00:00-17:00:00 excludes
	// 17:00:00. 24:00:00 is allowed only as the end, and 00:00:00-24:00:00 covers the whole day. Omitted means
	// any time. An empty list is rejected.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:items:Pattern=`^([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]-(24:00:00|([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9])$`
	// +optional
	TimePeriods []string `json:"timePeriods,omitempty"`
}

// ProxyUserSpec defines a proxy credential and its access rules.
type ProxyUserSpec struct {
	// serverRef names the ProxyServer. It is immutable.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="serverRef is immutable"
	ServerRef ProxyServerReference `json:"serverRef"`

	// username is the proxy login name. It is immutable.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="username is immutable"
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]{1,64}$`
	Username string `json:"username"`

	// secretName is the name of the generated credential Secret in the user's namespace. It is immutable.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="secretName is immutable"
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	SecretName string `json:"secretName"`

	// allow lists the access rules. An absent or empty list grants nothing.
	// +optional
	Allow []ProxyUserAllow `json:"allow,omitempty"`
}

// ProxyUserStatus reports the observed state of a ProxyUser.
type ProxyUserStatus struct {
	// observedGeneration is the spec generation the status was computed from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions describe credential issuance and whether the policy is applied.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ProxyUser is a proxy credential in its namespace with its access rules.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
type ProxyUser struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ProxyUserSpec   `json:"spec,omitempty"`
	Status ProxyUserStatus `json:"status,omitempty"`
}

// ProxyUserList contains a list of ProxyUser objects.
// +kubebuilder:object:root=true
type ProxyUserList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ProxyUser `json:"items"`
}

// ServerNamespace returns the namespace of the ProxyServer the user references.
func (u *ProxyUser) ServerNamespace() string {
	if u.Spec.ServerRef.Namespace != "" {
		return u.Spec.ServerRef.Namespace
	}
	return u.Namespace
}

func init() {
	SchemeBuilder.Register(&ProxyUser{}, &ProxyUserList{})
}
