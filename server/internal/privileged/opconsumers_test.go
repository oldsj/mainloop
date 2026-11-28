package privileged_test

import (
	"context"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/oldsj/mainloop/server/internal/privileged"
)

func onePasswordItem(namespace, name, itemPath string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "onepassword.com/v1", "kind": "OnePasswordItem",
		"metadata": map[string]any{"namespace": namespace, "name": name},
		"spec":     map[string]any{"itemPath": itemPath},
	}}
}

// Given OnePasswordItems in the cluster, Consumers names those whose itemPath points at the item,
// by id or title, in its vault by id or title, and no other.
func TestKubeOPConsumers(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "onepassword.com", Version: "v1", Resource: "onepassworditems"}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "OnePasswordItemList"},
		onePasswordItem("widgets", "by-title", "vaults/kubernetes/items/widgets-db"),
		onePasswordItem("kagent", "by-id", "vaults/vault-1/items/item-1"),
		onePasswordItem("kagent", "other-item", "vaults/kubernetes/items/other"),
		onePasswordItem("kagent", "other-vault", "vaults/Apps/items/widgets-db"),
		onePasswordItem("kagent", "malformed", "kubernetes/widgets-db"),
	)
	got, err := privileged.KubeOPConsumers{Client: client}.Consumers(context.Background(),
		privileged.OPItemInfo{VaultID: "vault-1", VaultTitle: "kubernetes", ItemID: "item-1", ItemTitle: "widgets-db"})
	if err != nil || !slices.Equal(got, []string{"kagent/by-id", "widgets/by-title"}) {
		t.Fatalf("consumers = %v, %v", got, err)
	}
}
