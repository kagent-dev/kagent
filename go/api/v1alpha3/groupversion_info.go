/*
Copyright 2025.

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

// Package v1alpha3 contains API Schema definitions for the api.kagent.dev v1alpha3 API group.
// +kubebuilder:object:generate=true
// +groupName=api.kagent.dev
package v1alpha3

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	// GroupVersion is group version used to register these objects.
	GroupVersion = schema.GroupVersion{Group: "api.kagent.dev", Version: "v1alpha3"}
	// SchemeGroupVersion is the conventional client-go name for GroupVersion.
	SchemeGroupVersion = GroupVersion

	// SchemeBuilder is used to add go types to the GroupVersionKind scheme.
	SchemeBuilder = runtime.NewSchemeBuilder(func(scheme *runtime.Scheme) error {
		metav1.AddToGroupVersion(scheme, GroupVersion)
		return nil
	})

	// AddToScheme adds the types in this group-version to the given scheme.
	AddToScheme = SchemeBuilder.AddToScheme

	// The kinds that model, MCP server, and egress policy references resolve.
	ModelConfigGroupKind = GroupVersion.WithKind("ModelConfig").GroupKind()
	// ModelGroupKind names a model in the egress gateway's catalog. It is not a
	// Kubernetes object.
	ModelGroupKind           = GroupVersion.WithKind("Model").GroupKind()
	RemoteMCPServerGroupKind = GroupVersion.WithKind("RemoteMCPServer").GroupKind()
	// MCPServerGroupKind names an MCP server in the egress gateway's catalog. It
	// is not a Kubernetes object.
	MCPServerGroupKind    = GroupVersion.WithKind("MCPServer").GroupKind()
	EgressPolicyGroupKind = GroupVersion.WithKind(EgressPolicyKind).GroupKind()
)
