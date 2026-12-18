package cmd

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/ViBiOh/kmux/pkg/client"
	"github.com/ViBiOh/kmux/pkg/resource"
)

const completionTimeout = 5 * time.Second

func getNamespace(kube client.Kube, namespace string, allNamespaces bool) string {
	if len(namespace) != 0 {
		return namespace
	}

	if !allNamespaces {
		return kube.Namespace
	}

	return ""
}

func listCommonObjects(ctx context.Context, kubeClients client.Array, namespace string, allNamespaces bool, lister resource.Lister) []string {
	ctx, cancel := context.WithTimeout(ctx, completionTimeout)
	defer cancel()

	var mutex sync.Mutex

	counts := make(map[string]uint64)

	var successCount uint64

	_ = kubeClients.Execute(ctx, func(ctx context.Context, kube client.Kube) error {
		items, err := lister(ctx, kube, getNamespace(kube, namespace, allNamespaces))
		if err != nil {
			return err
		}

		seen := make(map[string]struct{}, len(items))

		mutex.Lock()
		defer mutex.Unlock()

		successCount++

		for _, item := range items {
			if _, ok := seen[item]; ok {
				continue
			}

			seen[item] = struct{}{}
			counts[item]++
		}

		return nil
	})

	items := make([]string, 0, len(counts))

	for item, count := range counts {
		if count == successCount {
			items = append(items, item)
		}
	}

	slices.Sort(items)

	return items
}
