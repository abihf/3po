// Package v1alpha1 contains the 3proxy.labhf.dev/v1alpha1 API types.
//
// +kubebuilder:object:generate=true
// +groupName=3proxy.labhf.dev
//
//go:generate go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0 object paths="."
//go:generate go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0 crd paths="." output:crd:artifacts:config=../../config/crd
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	// GroupVersion is the group and version of the ProxyServer and ProxyUser kinds.
	GroupVersion = schema.GroupVersion{Group: "3proxy.labhf.dev", Version: "v1alpha1"}

	// SchemeBuilder registers the kinds of this group.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the kinds of this group to a runtime.Scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)
