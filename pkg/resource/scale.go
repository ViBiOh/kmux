package resource

import (
	"context"
	"fmt"

	"github.com/ViBiOh/kmux/pkg/client"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type scaleClient struct {
	get      func(context.Context, string, metav1.GetOptions) (*autoscalingv1.Scale, error)
	update   func(context.Context, string, *autoscalingv1.Scale, metav1.UpdateOptions) (*autoscalingv1.Scale, error)
	resource string
}

func GetScale(ctx context.Context, kube client.Kube, kind, name string) (*autoscalingv1.Scale, error) {
	scaler, err := scaleClientFor(kube, kind)
	if err != nil {
		return nil, err
	}

	scale, err := scaler.get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get %s scale: %w", scaler.resource, err)
	}

	return scale, nil
}

func UpdateScale(ctx context.Context, kube client.Kube, kind, name string, scale *autoscalingv1.Scale) error {
	scaler, err := scaleClientFor(kube, kind)
	if err != nil {
		return err
	}

	if _, err = scaler.update(ctx, name, scale, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update %s scale: %w", scaler.resource, err)
	}

	return nil
}

func scaleClientFor(kube client.Kube, kind string) (scaleClient, error) {
	switch kind {
	case "deploy", "deployment", "deployments":
		deployments := kube.AppsV1().Deployments(kube.Namespace)

		return scaleClient{resource: "deployment", get: deployments.GetScale, update: deployments.UpdateScale}, nil

	case "rs", "replicaset", "replicasets":
		replicaSets := kube.AppsV1().ReplicaSets(kube.Namespace)

		return scaleClient{resource: "replicaset", get: replicaSets.GetScale, update: replicaSets.UpdateScale}, nil

	case "sts", "statefulset", "statefulsets":
		statefulSets := kube.AppsV1().StatefulSets(kube.Namespace)

		return scaleClient{resource: "statefulset", get: statefulSets.GetScale, update: statefulSets.UpdateScale}, nil

	default:
		return scaleClient{}, unhandledError(kind)
	}
}
