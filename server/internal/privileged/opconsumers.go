package privileged

import (
	"context"
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var onePasswordItems = schema.GroupVersionResource{Group: "onepassword.com", Version: "v1", Resource: "onepassworditems"}

// KubeOPConsumers lists the cluster's OnePasswordItems with the executor's own read access
// (executor.onePasswordWrite renders it a cluster-wide get and list of that one resource).
type KubeOPConsumers struct {
	Client dynamic.Interface
}

// Consumers implements OPConsumers: the OnePasswordItems whose spec.itemPath is
// vaults/<vault>/items/<item>, each part an id or a name.
func (k KubeOPConsumers) Consumers(ctx context.Context, item OPItemInfo) ([]string, error) {
	var out []string
	opts := metav1.ListOptions{Limit: 500}
	for {
		list, err := k.Client.Resource(onePasswordItems).List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list OnePasswordItems: %w", err)
		}
		for _, o := range list.Items {
			path, _, _ := unstructured.NestedString(o.Object, "spec", "itemPath")
			parts := strings.Split(strings.Trim(path, "/"), "/")
			if len(parts) != 4 || parts[0] != "vaults" || parts[2] != "items" {
				continue
			}
			if (parts[1] == item.VaultID || parts[1] == item.VaultTitle) && (parts[3] == item.ItemID || parts[3] == item.ItemTitle) {
				out = append(out, o.GetNamespace()+"/"+o.GetName())
			}
		}
		if list.GetContinue() == "" {
			break
		}
		opts.Continue = list.GetContinue()
	}
	sort.Strings(out)
	return out, nil
}
