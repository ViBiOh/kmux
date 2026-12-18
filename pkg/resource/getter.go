package resource

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/ViBiOh/kmux/pkg/client"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	batchv1 "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
)

type PodFilter func(context.Context, client.Kube, v1.Pod) bool

func GetScale(ctx context.Context, kube client.Kube, kind, name string) (*autoscalingv1.Scale, error) {
	var (
		scale *autoscalingv1.Scale
		err   error
	)

	switch kind {
	case "deploy", "deployment", "deployments":
		scale, err = kube.AppsV1().Deployments(kube.Namespace).GetScale(ctx, name, metav1.GetOptions{})

	case "rs", "replicaset", "replicasets":
		scale, err = kube.AppsV1().ReplicaSets(kube.Namespace).GetScale(ctx, name, metav1.GetOptions{})

	case "sts", "statefulset", "statefulsets":
		scale, err = kube.AppsV1().StatefulSets(kube.Namespace).GetScale(ctx, name, metav1.GetOptions{})

	default:
		return nil, unhandledError(kind)
	}

	if err != nil {
		return nil, fmt.Errorf("get scale: %w", err)
	}

	return scale, nil
}

func GetPodSpec(ctx context.Context, kube client.Kube, kind, name string) (v1.PodSpec, error) {
	switch kind {
	case "cj", "cronjob", "cronjobs":
		item, err := kube.BatchV1().CronJobs(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return v1.PodSpec{}, fmt.Errorf("get cronjob: %w", err)
		}

		return item.Spec.JobTemplate.Spec.Template.Spec, nil

	case "ds", "daemonset", "daemonsets":
		item, err := kube.AppsV1().DaemonSets(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return v1.PodSpec{}, fmt.Errorf("get daemonset: %w", err)
		}

		return item.Spec.Template.Spec, nil

	case "deploy", "deployment", "deployments":
		item, err := kube.AppsV1().Deployments(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return v1.PodSpec{}, fmt.Errorf("get deployment: %w", err)
		}

		return item.Spec.Template.Spec, nil

	case "job", "jobs":
		item, err := kube.BatchV1().Jobs(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return v1.PodSpec{}, fmt.Errorf("get job: %w", err)
		}

		return item.Spec.Template.Spec, nil

	case "po", "pod", "pods":
		item, err := kube.CoreV1().Pods(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return v1.PodSpec{}, fmt.Errorf("get pod: %w", err)
		}

		return item.Spec, nil

	case "rs", "replicaset", "replicasets":
		item, err := kube.AppsV1().ReplicaSets(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return v1.PodSpec{}, fmt.Errorf("get replicaset: %w", err)
		}

		return item.Spec.Template.Spec, nil

	case "sts", "statefulset", "statefulsets":
		item, err := kube.AppsV1().StatefulSets(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return v1.PodSpec{}, fmt.Errorf("get statefulset: %w", err)
		}

		return item.Spec.Template.Spec, nil

	default:
		return v1.PodSpec{}, unhandledError(kind)
	}
}

func GetPodsSelector(ctx context.Context, kube client.Kube, kind, name string) (string, metav1.ListOptions, PodFilter, error) {
	switch kind {
	case "ns", "namespace", "namespaces":
		if len(name) == 0 {
			return kube.Namespace, metav1.ListOptions{}, nil, nil
		}

		return name, metav1.ListOptions{}, nil, nil

	case "po", "pod", "pods",
		"no", "node", "nodes":
		fieldSelector, err := podFieldSelectorGetter(kind, name)
		if err != nil {
			return "", metav1.ListOptions{}, nil, err
		}

		return kube.Namespace, metav1.ListOptions{FieldSelector: fieldSelector}, nil, nil

	case "svc", "service", "services":
		service, err := kube.CoreV1().Services(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return "", metav1.ListOptions{}, nil, fmt.Errorf("get service: %w", err)
		}

		return kube.Namespace, metav1.ListOptions{LabelSelector: labelSelectorFromMaps(service.Spec.Selector)}, nil, nil

	case "cj", "cronjob", "cronjobs":
		cronjob, err := kube.BatchV1().CronJobs(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return "", metav1.ListOptions{}, nil, fmt.Errorf("get cronjob: %w", err)
		}

		return kube.Namespace, metav1.ListOptions{LabelSelector: "job-name"}, cronJobPodFilter(cronjob), nil

	default:
		labelSelector, err := podLabelSelectorGetter(ctx, kube, kind, name)
		if err != nil {
			return "", metav1.ListOptions{}, nil, err
		}

		selector, err := selectorFromLabelSelector(labelSelector)
		if err != nil {
			return "", metav1.ListOptions{}, nil, err
		}

		return kube.Namespace, metav1.ListOptions{LabelSelector: selector}, nil, nil
	}
}

func cronJobPodFilter(cronjob *batchv1.CronJob) PodFilter {
	var mutex sync.Mutex

	owned := make(map[string]bool)

	return func(ctx context.Context, kube client.Kube, pod v1.Pod) bool {
		for _, podReference := range pod.OwnerReferences {
			if podReference.Kind != "Job" {
				continue
			}

			mutex.Lock()
			isOwned, ok := owned[podReference.Name]
			mutex.Unlock()

			if !ok {
				job, err := kube.BatchV1().Jobs(cronjob.Namespace).Get(ctx, podReference.Name, metav1.GetOptions{})
				if err != nil {
					kube.Warn("get job `%s`: %s", podReference.Name, err)

					continue
				}

				for _, jobReference := range job.OwnerReferences {
					if jobReference.UID == cronjob.UID {
						isOwned = true

						break
					}
				}

				mutex.Lock()
				owned[podReference.Name] = isOwned
				mutex.Unlock()
			}

			if isOwned {
				return true
			}
		}

		return false
	}
}

func selectorFromLabelSelector(labelSelector *metav1.LabelSelector) (string, error) {
	if labelSelector == nil {
		return "", errors.New("resource has no selector")
	}

	selector, err := metav1.LabelSelectorAsSelector(labelSelector)
	if err != nil {
		return "", fmt.Errorf("convert label selector: %w", err)
	}

	return selector.String(), nil
}

func podLabelSelectorGetter(ctx context.Context, kube client.Kube, kind, name string) (*metav1.LabelSelector, error) {
	switch kind {
	case "ds", "daemonset", "daemonsets":
		item, err := kube.AppsV1().DaemonSets(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("get daemonset: %w", err)
		}

		return item.Spec.Selector, nil

	case "deploy", "deployment", "deployments":
		item, err := kube.AppsV1().Deployments(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("get deployment: %w", err)
		}

		return item.Spec.Selector, nil

	case "job", "jobs":
		item, err := kube.BatchV1().Jobs(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("get job: %w", err)
		}

		return item.Spec.Selector, nil

	case "sts", "statefulset", "statefulsets":
		item, err := kube.AppsV1().StatefulSets(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("get statefulset: %w", err)
		}

		return item.Spec.Selector, nil

	default:
		return nil, unhandledError(kind)
	}
}

func podFieldSelectorGetter(kind, name string) (string, error) {
	switch kind {
	case "po", "pod", "pods":
		return fields.OneTermEqualSelector("metadata.name", name).String(), nil

	case "no", "node", "nodes":
		return fields.OneTermEqualSelector("spec.nodeName", name).String(), nil

	default:
		return "", unhandledError(kind)
	}
}

func labelSelectorFromMaps(labelMap map[string]string) string {
	return labels.SelectorFromSet(labels.Set(labelMap)).String()
}

func unhandledError(kind string) error {
	return fmt.Errorf("unhandled resource type `%s`", kind)
}
