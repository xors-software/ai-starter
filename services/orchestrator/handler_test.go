package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"

	tokenlib "github.com/your-org/agent-sandbox-kit/lib/token"
)

// --- Fake dynamic client for testing ---

type fakeDynamicClient struct {
	dynamic.Interface
	resources map[string]*fakeDynamicResource
}

type fakeDynamicResource struct {
	dynamic.ResourceInterface
	mu      sync.Mutex
	objects map[string]*unstructured.Unstructured
	counter int
}

func newFakeDynamicClient() *fakeDynamicClient {
	return &fakeDynamicClient{
		resources: make(map[string]*fakeDynamicResource),
	}
}

func (f *fakeDynamicClient) Resource(resource schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	key := resource.String()
	if _, ok := f.resources[key]; !ok {
		f.resources[key] = &fakeDynamicResource{
			objects: make(map[string]*unstructured.Unstructured),
		}
	}
	return &fakeNamespaceable{resource: f.resources[key]}
}

type fakeNamespaceable struct {
	dynamic.NamespaceableResourceInterface
	resource *fakeDynamicResource
}

func (f *fakeNamespaceable) Namespace(ns string) dynamic.ResourceInterface {
	return f.resource
}

func (r *fakeDynamicResource) Create(ctx context.Context, obj *unstructured.Unstructured, opts metav1.CreateOptions, subresources ...string) (*unstructured.Unstructured, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counter++

	name := obj.GetName()
	if name == "" {
		genName := obj.GetGenerateName()
		name = fmt.Sprintf("%s%d", genName, r.counter)
	}

	result := obj.DeepCopy()
	result.SetName(name)
	result.SetCreationTimestamp(metav1.Now())
	r.objects[name] = result
	return result, nil
}

func (r *fakeDynamicResource) Get(ctx context.Context, name string, opts metav1.GetOptions, subresources ...string) (*unstructured.Unstructured, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	obj, ok := r.objects[name]
	if !ok {
		return nil, fmt.Errorf("not found: %s", name)
	}
	return obj.DeepCopy(), nil
}

func (r *fakeDynamicResource) Delete(ctx context.Context, name string, opts metav1.DeleteOptions, subresources ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.objects[name]; !ok {
		return fmt.Errorf("not found: %s", name)
	}
	delete(r.objects, name)
	return nil
}

func (r *fakeDynamicResource) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, subresources ...string) (*unstructured.Unstructured, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	obj, ok := r.objects[name]
	if !ok {
		return nil, fmt.Errorf("not found: %s", name)
	}
	return obj.DeepCopy(), nil
}

// Stubs for unused interface methods.
func (r *fakeDynamicResource) Update(ctx context.Context, obj *unstructured.Unstructured, opts metav1.UpdateOptions, subresources ...string) (*unstructured.Unstructured, error) {
	return nil, fmt.Errorf("not implemented")
}
func (r *fakeDynamicResource) UpdateStatus(ctx context.Context, obj *unstructured.Unstructured, opts metav1.UpdateOptions) (*unstructured.Unstructured, error) {
	return nil, fmt.Errorf("not implemented")
}
func (r *fakeDynamicResource) DeleteCollection(ctx context.Context, opts metav1.DeleteOptions, listOpts metav1.ListOptions) error {
	return fmt.Errorf("not implemented")
}
func (r *fakeDynamicResource) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	return nil, fmt.Errorf("not implemented")
}
func (r *fakeDynamicResource) Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
	return nil, fmt.Errorf("not implemented")
}
func (r *fakeDynamicResource) Apply(ctx context.Context, name string, obj *unstructured.Unstructured, opts metav1.ApplyOptions, subresources ...string) (*unstructured.Unstructured, error) {
	return nil, fmt.Errorf("not implemented")
}
func (r *fakeDynamicResource) ApplyStatus(ctx context.Context, name string, obj *unstructured.Unstructured, opts metav1.ApplyOptions) (*unstructured.Unstructured, error) {
	return nil, fmt.Errorf("not implemented")
}

// --- Test helpers ---

func newTestHandler(t *testing.T) (*Handler, *fakeDynamicClient) {
	t.Helper()
	tokenSvc, err := tokenlib.NewService(tokenlib.Config{
		SigningKey:  "handler-test-key",
		DefaultTTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	fake := newFakeDynamicClient()
	k8s := &KubernetesClient{client: fake}

	return &Handler{
		tokenSvc:  tokenSvc,
		k8s:       k8s,
		namespace: "test-ns",
	}, fake
}

// --- Handler tests ---

func TestCreateSandbox_Success(t *testing.T) {
	h, _ := newTestHandler(t)

	body := `{"user_id":"alice","conversation_id":"conv-1"}`
	req := httptest.NewRequest("POST", "/sandbox", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	h.CreateSandbox(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201. body: %s", w.Code, w.Body.String())
	}

	var resp CreateSandboxResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if resp.SandboxID == "" {
		t.Error("SandboxID should not be empty")
	}
	if resp.Token == "" {
		t.Error("Token should not be empty")
	}
	if resp.ConversationID != "conv-1" {
		t.Errorf("ConversationID = %q, want 'conv-1'", resp.ConversationID)
	}
	if resp.Status != "creating" {
		t.Errorf("Status = %q, want 'creating'", resp.Status)
	}

	// Validate the returned token.
	claims, err := h.tokenSvc.Validate(resp.Token)
	if err != nil {
		t.Fatalf("returned token is invalid: %v", err)
	}
	if claims.UserID != "alice" {
		t.Errorf("token UserID = %q, want 'alice'", claims.UserID)
	}
	if claims.SandboxID != resp.SandboxID {
		t.Errorf("token SandboxID = %q, want %q", claims.SandboxID, resp.SandboxID)
	}
}

func TestCreateSandbox_MissingUserID(t *testing.T) {
	h, _ := newTestHandler(t)

	body := `{"conversation_id":"conv-1"}`
	req := httptest.NewRequest("POST", "/sandbox", strings.NewReader(body))
	w := httptest.NewRecorder()

	h.CreateSandbox(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

func TestCreateSandbox_MissingConversationID(t *testing.T) {
	h, _ := newTestHandler(t)

	body := `{"user_id":"alice"}`
	req := httptest.NewRequest("POST", "/sandbox", strings.NewReader(body))
	w := httptest.NewRecorder()

	h.CreateSandbox(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

func TestCreateSandbox_InvalidJSON(t *testing.T) {
	h, _ := newTestHandler(t)

	req := httptest.NewRequest("POST", "/sandbox", strings.NewReader("not json"))
	w := httptest.NewRecorder()

	h.CreateSandbox(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

func TestCreateSandbox_DefaultTemplate(t *testing.T) {
	h, fake := newTestHandler(t)

	body := `{"user_id":"alice","conversation_id":"conv-1"}`
	req := httptest.NewRequest("POST", "/sandbox", strings.NewReader(body))
	w := httptest.NewRecorder()

	h.CreateSandbox(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", w.Code)
	}

	// Verify the CRD was created with the default template.
	gvr := sandboxClaimGVR.String()
	resource := fake.resources[gvr]
	if resource == nil {
		t.Fatal("no SandboxClaim resources created")
	}

	resource.mu.Lock()
	defer resource.mu.Unlock()
	if len(resource.objects) != 1 {
		t.Fatalf("expected 1 SandboxClaim, got %d", len(resource.objects))
	}
	for _, obj := range resource.objects {
		templateRef, _, _ := unstructured.NestedString(obj.Object, "spec", "templateRef", "name")
		if templateRef != "default" {
			t.Errorf("templateRef = %q, want 'default'", templateRef)
		}
	}
}

func TestGetSandbox_Success(t *testing.T) {
	h, _ := newTestHandler(t)

	// Create a sandbox first.
	body := `{"user_id":"alice","conversation_id":"conv-1"}`
	createReq := httptest.NewRequest("POST", "/sandbox", strings.NewReader(body))
	createW := httptest.NewRecorder()
	h.CreateSandbox(createW, createReq)

	var createResp CreateSandboxResponse
	json.NewDecoder(createW.Body).Decode(&createResp)

	// Now get its status.
	getReq := httptest.NewRequest("GET", "/sandbox/"+createResp.SandboxID, nil)
	getReq.SetPathValue("id", createResp.SandboxID)
	getW := httptest.NewRecorder()
	h.GetSandbox(getW, getReq)

	if getW.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200. body: %s", getW.Code, getW.Body.String())
	}

	var status SandboxStatusResponse
	json.NewDecoder(getW.Body).Decode(&status)

	if status.SandboxID != createResp.SandboxID {
		t.Errorf("SandboxID = %q, want %q", status.SandboxID, createResp.SandboxID)
	}
	if status.UserID != "alice" {
		t.Errorf("UserID = %q, want 'alice'", status.UserID)
	}
}

func TestGetSandbox_NotFound(t *testing.T) {
	h, _ := newTestHandler(t)

	req := httptest.NewRequest("GET", "/sandbox/nonexistent", nil)
	req.SetPathValue("id", "nonexistent")
	w := httptest.NewRecorder()
	h.GetSandbox(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
}

func TestDeleteSandbox_Success(t *testing.T) {
	h, _ := newTestHandler(t)

	// Create a sandbox.
	body := `{"user_id":"alice","conversation_id":"conv-1"}`
	createReq := httptest.NewRequest("POST", "/sandbox", strings.NewReader(body))
	createW := httptest.NewRecorder()
	h.CreateSandbox(createW, createReq)

	var createResp CreateSandboxResponse
	json.NewDecoder(createW.Body).Decode(&createResp)

	// Delete it.
	delReq := httptest.NewRequest("DELETE", "/sandbox/"+createResp.SandboxID, nil)
	delReq.SetPathValue("id", createResp.SandboxID)
	delW := httptest.NewRecorder()
	h.DeleteSandbox(delW, delReq)

	if delW.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", delW.Code)
	}

	// Verify it's gone.
	getReq := httptest.NewRequest("GET", "/sandbox/"+createResp.SandboxID, nil)
	getReq.SetPathValue("id", createResp.SandboxID)
	getW := httptest.NewRecorder()
	h.GetSandbox(getW, getReq)

	if getW.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", getW.Code)
	}
}

func TestDeleteSandbox_NotFound(t *testing.T) {
	h, _ := newTestHandler(t)

	req := httptest.NewRequest("DELETE", "/sandbox/nonexistent", nil)
	req.SetPathValue("id", "nonexistent")
	w := httptest.NewRecorder()
	h.DeleteSandbox(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 for deleting non-existent sandbox", w.Code)
	}
}

func TestHealth(t *testing.T) {
	h, _ := newTestHandler(t)

	req := httptest.NewRequest("GET", "/health", nil)
	w := httptest.NewRecorder()
	h.Health(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)

	if resp["status"] != "ok" {
		t.Errorf("status = %q, want 'ok'", resp["status"])
	}
}
