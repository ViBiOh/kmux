package env

import (
	"context"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/ViBiOh/kmux/pkg/client"
	"github.com/ViBiOh/kmux/pkg/output"
	"github.com/ViBiOh/kmux/pkg/resource"
	v1 "k8s.io/api/core/v1"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const maxConcurrentFetch = 8

var (
	phaseRanks = map[v1.PodPhase]int{
		v1.PodRunning:   0,
		v1.PodSucceeded: 1,
		v1.PodFailed:    2,
		v1.PodPending:   3,
		v1.PodUnknown:   4,
	}

	envLabels      = regexp.MustCompile(`metadata\.labels\[["']?(.*?)["']?\]`)
	envAnnotations = regexp.MustCompile(`metadata\.annotations\[["']?(.*?)["']?\]`)
)

type envValue struct {
	data   map[string]string
	source string
}

func (ev envValue) String() string {
	header := output.Yellow.Sprintf("# %s\n", output.Sanitize(ev.source))

	entries := make([]string, 0, len(ev.data))

	for key, value := range ev.data {
		entries = append(entries, fmt.Sprintf("%s=%s\n", output.Sanitize(key), output.Sanitize(value)))
	}

	slices.Sort(entries)

	return header + strings.Join(entries, "")
}

type Getter struct {
	containerRegexp *regexp.Regexp
	kind            string
	name            string
}

func NewGetter(kind, name string) Getter {
	return Getter{
		kind: kind,
		name: name,
	}
}

func (g Getter) WithContainerRegexp(containerRegexp *regexp.Regexp) Getter {
	g.containerRegexp = containerRegexp

	return g
}

func (g Getter) Get(ctx context.Context, kube client.Kube) error {
	podSpec, err := resource.GetPodSpec(ctx, kube, g.kind, g.name)
	if err != nil {
		return fmt.Errorf("get pod spec: %w", err)
	}

	pods, err := resource.ListPods(ctx, kube, g.kind, g.name)
	if err != nil {
		return fmt.Errorf("list pods: %w", err)
	}

	mostLivePod := getMostLivePod(pods)
	containers := resource.SelectedContainers(podSpec, g.containerRegexp)

	var node v1.Node

	if len(mostLivePod.Spec.NodeName) != 0 && needsNode(containers) {
		podNode, err := kube.CoreV1().Nodes().Get(ctx, mostLivePod.Spec.NodeName, metav1.GetOptions{})
		if err != nil {
			kube.Warn("get node, unset limits are left empty: %s", err)
		} else {
			node = *podNode
		}
	}

	configMaps, secrets := getEnvDependencies(ctx, kube, containers)

	for _, container := range containers {
		values := getEnv(container, mostLivePod, node, configMaps, secrets)

		if len(values) == 0 {
			continue
		}

		var containerOutput strings.Builder

		for _, value := range values {
			containerOutput.WriteString(value.String())
		}

		outputter := kube.Outputter

		if len(containers) != 1 {
			outputter = kube.Child(false, output.Green.Sprintf("[%s]", container.Name))
		}

		outputter.Std("%s", containerOutput.String())
	}

	return nil
}

func getMostLivePod(pods []v1.Pod) v1.Pod {
	var best v1.Pod

	bestRank := len(phaseRanks)

	for _, pod := range pods {
		rank, ok := phaseRanks[pod.Status.Phase]
		if !ok || rank >= bestRank {
			continue
		}

		best, bestRank = pod, rank
	}

	return best
}

func getEnv(container v1.Container, pod v1.Pod, node v1.Node, configMaps, secrets map[string]map[string]string) []envValue {
	var envValues []envValue

	for _, envFrom := range container.EnvFrom {
		var (
			key     string
			content map[string]string
		)

		if envFrom.ConfigMapRef != nil {
			key, content = getEnvFromSource(configMaps, "configmap", envFrom.Prefix, envFrom.ConfigMapRef.Name, envFrom.ConfigMapRef.Optional)
		} else if envFrom.SecretRef != nil {
			key, content = getEnvFromSource(secrets, "secret", envFrom.Prefix, envFrom.SecretRef.Name, envFrom.SecretRef.Optional)
		}

		envValues = append(envValues, envValue{
			source: key,
			data:   content,
		})
	}

	if len(container.Env) > 0 {
		inline := make(map[string]string, len(container.Env))

		for _, env := range container.Env {
			inline[env.Name] = getInlineEnv(pod, container, node, env, configMaps, secrets)
		}

		envValues = append(envValues, envValue{
			source: "inline",
			data:   inline,
		})
	}

	return envValues
}

// An unset limit falls back to the node allocatable.
func needsNode(containers []v1.Container) bool {
	for _, container := range containers {
		for _, env := range container.Env {
			if env.ValueFrom != nil && env.ValueFrom.ResourceFieldRef != nil && strings.HasPrefix(env.ValueFrom.ResourceFieldRef.Resource, "limits.") {
				return true
			}
		}
	}

	return false
}

func getEnvDependencies(ctx context.Context, kube client.Kube, containers []v1.Container) (map[string]map[string]string, map[string]map[string]string) {
	wantedConfigMaps, wantedSecrets := gatherEnvDependencies(containers)

	configMaps := make(map[string]map[string]string, len(wantedConfigMaps))
	secrets := make(map[string]map[string]string, len(wantedSecrets))

	var (
		fetching sync.WaitGroup
		mutex    sync.Mutex
	)

	limiter := make(chan struct{}, maxConcurrentFetch)

	for _, name := range wantedConfigMaps {
		limiter <- struct{}{}

		fetching.Go(func() {
			defer func() { <-limiter }()

			configMap, err := kube.CoreV1().ConfigMaps(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				kube.Err("get configmap `%s`: %s", name, err)

				return
			}

			mutex.Lock()
			defer mutex.Unlock()

			configMaps[name] = configMap.Data
		})
	}

	for _, name := range wantedSecrets {
		limiter <- struct{}{}

		fetching.Go(func() {
			defer func() { <-limiter }()

			secret, err := kube.CoreV1().Secrets(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				kube.Err("get secret `%s`: %s", name, err)

				return
			}

			data := make(map[string]string, len(secret.Data))

			for key, value := range secret.Data {
				data[key] = string(value)
			}

			mutex.Lock()
			defer mutex.Unlock()

			secrets[name] = data
		})
	}

	fetching.Wait()

	return configMaps, secrets
}

func gatherEnvDependencies(containers []v1.Container) ([]string, []string) {
	configMaps := make(map[string]struct{})
	secrets := make(map[string]struct{})

	for _, container := range containers {
		for _, env := range container.Env {
			if env.ValueFrom == nil {
				continue
			}

			if env.ValueFrom.ConfigMapKeyRef != nil {
				configMaps[env.ValueFrom.ConfigMapKeyRef.Name] = struct{}{}
			} else if env.ValueFrom.SecretKeyRef != nil {
				secrets[env.ValueFrom.SecretKeyRef.Name] = struct{}{}
			}
		}

		for _, envFrom := range container.EnvFrom {
			if envFrom.ConfigMapRef != nil {
				configMaps[envFrom.ConfigMapRef.Name] = struct{}{}
			} else if envFrom.SecretRef != nil {
				secrets[envFrom.SecretRef.Name] = struct{}{}
			}
		}
	}

	return slices.Sorted(maps.Keys(configMaps)), slices.Sorted(maps.Keys(secrets))
}

func getEnvFromSource(storage map[string]map[string]string, kind, prefix, name string, optional *bool) (string, map[string]string) {
	keyName := fmt.Sprintf("%s %s", kind, name)

	values, ok := storage[name]
	if !ok && isRequired(optional) {
		return keyName, map[string]string{"error": fmt.Sprintf("<%s not optional and not found>", kind)}
	}

	content := make(map[string]string, len(values))

	for key, value := range values {
		content[prefix+key] = value
	}

	return keyName, content
}

func getInlineEnv(pod v1.Pod, container v1.Container, node v1.Node, envVar v1.EnvVar, configMaps, secrets map[string]map[string]string) string {
	if len(envVar.Value) > 0 {
		return envVar.Value
	}

	return getValueFrom(pod, container, node, envVar, configMaps, secrets)
}

func getValueFrom(pod v1.Pod, container v1.Container, node v1.Node, envVar v1.EnvVar, configMaps, secrets map[string]map[string]string) string {
	if envVar.ValueFrom == nil {
		return ""
	}

	if envVar.ValueFrom.ConfigMapKeyRef != nil {
		return getValueFromRef(configMaps, "configmap", envVar.ValueFrom.ConfigMapKeyRef.Name, envVar.ValueFrom.ConfigMapKeyRef.Key, envVar.ValueFrom.ConfigMapKeyRef.Optional)
	}

	if envVar.ValueFrom.SecretKeyRef != nil {
		return getValueFromRef(secrets, "secret", envVar.ValueFrom.SecretKeyRef.Name, envVar.ValueFrom.SecretKeyRef.Key, envVar.ValueFrom.SecretKeyRef.Optional)
	}

	if envVar.ValueFrom.FieldRef != nil {
		return getEnvFieldRef(pod, *envVar.ValueFrom.FieldRef)
	}

	if envVar.ValueFrom.ResourceFieldRef != nil {
		return getEnvResourceRef(container, node, *envVar.ValueFrom.ResourceFieldRef)
	}

	return ""
}

func getValueFromRef(storage map[string]map[string]string, kind, name, key string, optional *bool) string {
	values, ok := storage[name]
	if !ok {
		if isRequired(optional) {
			return fmt.Sprintf("<%s `%s` not optional and not found>", kind, name)
		}

		return ""
	}

	return values[key]
}

func isRequired(optional *bool) bool {
	return optional == nil || !*optional
}

func getEnvFieldRef(pod v1.Pod, field v1.ObjectFieldSelector) string {
	if matches := envLabels.FindStringSubmatch(field.FieldPath); len(matches) > 1 {
		return pod.Labels[matches[1]]
	}

	if matches := envAnnotations.FindStringSubmatch(field.FieldPath); len(matches) > 1 {
		return pod.Annotations[matches[1]]
	}

	switch field.FieldPath {
	case "metadata.name":
		return pod.GetName()

	case "metadata.namespace":
		return pod.GetNamespace()

	case "spec.nodeName":
		return pod.Spec.NodeName

	case "spec.serviceAccountName":
		return pod.Spec.ServiceAccountName

	case "status.hostIP":
		return pod.Status.HostIP

	case "status.podIP":
		return pod.Status.PodIP

	case "status.podIPs":
		podIPs := make([]string, len(pod.Status.PodIPs))

		for index, podIP := range pod.Status.PodIPs {
			podIPs[index] = podIP.IP
		}

		return strings.Join(podIPs, ",")

	default:
		return fmt.Sprintf("<`%s` field ref not implemented>", field.FieldPath)
	}
}

func getEnvResourceRef(container v1.Container, node v1.Node, fieldSelector v1.ResourceFieldSelector) string {
	switch fieldSelector.Resource {
	case "limits.cpu":
		return getResourceLimit(*container.Resources.Limits.Cpu(), *node.Status.Allocatable.Cpu(), fieldSelector.Divisor)

	case "limits.memory":
		return getResourceLimit(*container.Resources.Limits.Memory(), *node.Status.Allocatable.Memory(), fieldSelector.Divisor)

	case "limits.ephemeral-storage":
		return getResourceLimit(*container.Resources.Limits.StorageEphemeral(), *node.Status.Allocatable.StorageEphemeral(), fieldSelector.Divisor)

	case "requests.cpu":
		if container.Resources.Requests == nil {
			return ""
		}

		return getResourceRequest(*container.Resources.Requests.Cpu(), fieldSelector.Divisor)

	case "requests.memory":
		if container.Resources.Requests == nil {
			return ""
		}

		return getResourceRequest(*container.Resources.Requests.Memory(), fieldSelector.Divisor)

	case "requests.ephemeral-storage":
		if container.Resources.Requests == nil {
			return ""
		}

		return getResourceRequest(*container.Resources.Requests.StorageEphemeral(), fieldSelector.Divisor)

	default:
		return ""
	}
}

func getResourceLimit(defined, node, divisor apiresource.Quantity) string {
	limit := defined.MilliValue()
	if limit == 0 {
		limit = node.MilliValue()
	}

	if limit == 0 {
		return ""
	}

	return roundedUp(limit, divisor)
}

func getResourceRequest(defined, divisor apiresource.Quantity) string {
	request := defined.MilliValue()
	if request == 0 {
		return "0"
	}

	return roundedUp(request, divisor)
}

func roundedUp(milliValue int64, divisor apiresource.Quantity) string {
	divider := divisor.MilliValue()
	if divider == 0 {
		divider = 1000
	}

	return fmt.Sprintf("%.0f", math.Ceil(float64(milliValue)/float64(divider)))
}
