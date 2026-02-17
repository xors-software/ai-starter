package main

import (
	"context"
	"fmt"
	"log/slog"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// SandboxClaim GVR for the agent-sandbox CRD.
var sandboxClaimGVR = schema.GroupVersionResource{
	Group:    "agent-sandbox.sigs.k8s.io",
	Version:  "v1alpha1",
	Resource: "sandboxclaims",
}

// KubernetesClient wraps the dynamic Kubernetes client for sandbox operations.
type KubernetesClient struct {
	client dynamic.Interface
}

// SandboxClaimSpec defines the fields needed to create a SandboxClaim.
type SandboxClaimSpec struct {
	UserID         string
	ConversationID string
	Template       string
}

func newKubernetesClient() (*KubernetesClient, error) {
	// Try in-cluster config first (when running inside K8s), fall back to kubeconfig.
	config, err := rest.InClusterConfig()
	if err != nil {
		slog.Info("not running in-cluster, trying kubeconfig")
		config, err = clientcmd.BuildConfigFromFlags("", clientcmd.RecommendedHomeFile)
		if err != nil {
			return nil, fmt.Errorf("building kubernetes config: %w", err)
		}
	}

	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("creating dynamic client: %w", err)
	}

	return &KubernetesClient{client: client}, nil
}

// CreateSandboxClaim creates a SandboxClaim CR and returns the generated name.
func (k *KubernetesClient) CreateSandboxClaim(ctx context.Context, namespace string, spec SandboxClaimSpec) (string, error) {
	claim := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "agent-sandbox.sigs.k8s.io/v1alpha1",
			"kind":       "SandboxClaim",
			"metadata": map[string]interface{}{
				"generateName": "sandbox-",
				"namespace":    namespace,
				"labels": map[string]interface{}{
					"app.kubernetes.io/managed-by": "agent-sandbox-kit",
					"sandbox.agent/user-id":        spec.UserID,
					"sandbox.agent/conversation-id": spec.ConversationID,
				},
			},
			"spec": map[string]interface{}{
				"templateRef": map[string]interface{}{
					"name": spec.Template,
				},
				"env": []interface{}{
					map[string]interface{}{
						"name":  "USER_ID",
						"value": spec.UserID,
					},
					map[string]interface{}{
						"name":  "CONVERSATION_ID",
						"value": spec.ConversationID,
					},
				},
				"volumes": []interface{}{
					map[string]interface{}{
						"name": "user-data",
						"nfs": map[string]interface{}{
							"server": envOrDefault("NFS_SERVER", "nfs-server.storage.svc.cluster.local"),
							"path":   fmt.Sprintf("/users/%s", spec.UserID),
						},
					},
					map[string]interface{}{
						"name":     "scratch",
						"emptyDir": map[string]interface{}{},
					},
				},
				"volumeMounts": []interface{}{
					map[string]interface{}{
						"name":      "user-data",
						"mountPath": "/data/user",
						"readOnly":  false,
					},
					map[string]interface{}{
						"name":      "scratch",
						"mountPath": "/data/scratch",
					},
				},
			},
		},
	}

	result, err := k.client.Resource(sandboxClaimGVR).Namespace(namespace).Create(ctx, claim, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("creating SandboxClaim: %w", err)
	}

	return result.GetName(), nil
}

// GetSandboxStatus returns the current status of a sandbox.
func (k *KubernetesClient) GetSandboxStatus(ctx context.Context, namespace, name string) (*SandboxStatusResponse, error) {
	result, err := k.client.Resource(sandboxClaimGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("getting SandboxClaim %s: %w", name, err)
	}

	labels := result.GetLabels()
	status, _, _ := unstructured.NestedString(result.Object, "status", "phase")
	if status == "" {
		status = "unknown"
	}

	return &SandboxStatusResponse{
		SandboxID:      name,
		UserID:         labels["sandbox.agent/user-id"],
		ConversationID: labels["sandbox.agent/conversation-id"],
		Status:         status,
		CreatedAt:      result.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
	}, nil
}

// DeleteSandboxClaim deletes a SandboxClaim, triggering the controller to clean up the pod.
func (k *KubernetesClient) DeleteSandboxClaim(ctx context.Context, namespace, name string) error {
	err := k.client.Resource(sandboxClaimGVR).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil {
		return fmt.Errorf("deleting SandboxClaim %s: %w", name, err)
	}
	return nil
}

// InjectToken updates the sandbox's environment to include the session token.
// This patches the SandboxClaim to add the SANDBOX_TOKEN env var.
func (k *KubernetesClient) InjectToken(ctx context.Context, namespace, name, sessionToken string) error {
	patch := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"spec": map[string]interface{}{
				"env": []interface{}{
					map[string]interface{}{
						"name":  "SANDBOX_TOKEN",
						"value": sessionToken,
					},
				},
			},
		},
	}

	patchBytes, err := patch.MarshalJSON()
	if err != nil {
		return fmt.Errorf("marshaling patch: %w", err)
	}

	_, err = k.client.Resource(sandboxClaimGVR).Namespace(namespace).Patch(
		ctx, name, types.MergePatchType, patchBytes, metav1.PatchOptions{},
	)
	if err != nil {
		return fmt.Errorf("patching SandboxClaim %s with token: %w", name, err)
	}
	return nil
}
