package resource

import (
	"context"
	"errors"
	"regexp"
	goruntime "runtime"
	"testing"
	"time"

	"github.com/ViBiOh/kmux/pkg/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	batchv1 "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	kubetesting "k8s.io/client-go/testing"
)

const testNamespace = "default"

func newKube(objects ...runtime.Object) client.Kube {
	return client.New("test", testNamespace, nil, fake.NewClientset(objects...))
}

func TestIsService(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		name string
		want bool
	}{
		"short":    {"svc", true},
		"singular": {"service", true},
		"plural":   {"services", true},
		"other":    {"deployment", false},
		"empty":    {"", false},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, testCase.want, IsService(testCase.name))
		})
	}
}

func TestSelectedContainers(t *testing.T) {
	t.Parallel()

	spec := v1.PodSpec{
		InitContainers: []v1.Container{{Name: "init"}, {Name: "init-config"}},
		Containers:     []v1.Container{{Name: "app"}, {Name: "sidecar"}},
	}

	cases := map[string]struct {
		filter *regexp.Regexp
		want   []string
	}{
		"no filter keeps everything, init containers first": {
			nil,
			[]string{"init", "init-config", "app", "sidecar"},
		},
		"filter on a regular container": {
			regexp.MustCompile("^app$"),
			[]string{"app"},
		},
		"filter on init containers": {
			regexp.MustCompile("^init"),
			[]string{"init", "init-config"},
		},
		"filter matching nothing": {
			regexp.MustCompile("nope"),
			[]string{},
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			got := SelectedContainers(spec, testCase.filter)

			names := make([]string, 0, len(got))

			for _, container := range got {
				names = append(names, container.Name)
			}

			assert.Equal(t, testCase.want, names)

			assert.Equal(t, []string{"init", "init-config"}, []string{spec.InitContainers[0].Name, spec.InitContainers[1].Name}, "the given spec must not be modified")
			assert.Len(t, spec.Containers, 2, "the given spec must not be modified")
		})
	}
}

func TestListerFor(t *testing.T) {
	t.Parallel()

	objects := []runtime.Object{
		&appsv1.Deployment{Name: "web", Namespace: testNamespace},
		&appsv1.Deployment{Name: "api", Namespace: testNamespace},
		&appsv1.Deployment{Name: "other", Namespace: "kube-system"},
		&appsv1.StatefulSet{Name: "db", Namespace: testNamespace},
		&appsv1.ReplicaSet{Name: "web-123", Namespace: testNamespace},
		&appsv1.DaemonSet{Name: "agent", Namespace: testNamespace},
		&batchv1.CronJob{Name: "cleaner", Namespace: testNamespace},
		&batchv1.Job{Name: "migration", Namespace: testNamespace},
		&v1.Pod{Name: "web-123-abc", Namespace: testNamespace},
		&v1.Service{Name: "web-svc", Namespace: testNamespace},
		&v1.Namespace{Name: testNamespace},
		&v1.Node{Name: "node-1"},
	}

	cases := map[string]struct {
		kind string
		want []string
	}{
		"cronjobs":     {"cj", []string{"cleaner"}},
		"daemonsets":   {"daemonset", []string{"agent"}},
		"deployments":  {"deployments", []string{"api", "web"}},
		"jobs":         {"job", []string{"migration"}},
		"pods":         {"po", []string{"web-123-abc"}},
		"replicasets":  {"rs", []string{"web-123"}},
		"statefulsets": {"sts", []string{"db"}},
		"services":     {"svc", []string{"web-svc"}},
		"namespaces":   {"ns", []string{testNamespace}},
		"nodes":        {"no", []string{"node-1"}},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			lister, err := ListerFor(testCase.kind)
			require.NoError(t, err)
			require.NotNil(t, lister)

			got, err := lister(t.Context(), newKube(objects...), testNamespace)
			require.NoError(t, err)

			assert.ElementsMatch(t, testCase.want, got)
		})
	}
}

func TestListerForUnhandled(t *testing.T) {
	t.Parallel()

	lister, err := ListerFor("configmap")

	assert.Nil(t, lister)
	assert.ErrorContains(t, err, "unhandled resource type `configmap`")
}

func TestSelectorFromLabelSelector(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		selector *metav1.LabelSelector
		want     string
		wantErr  string
	}{
		"nil selector": {
			nil,
			"",
			"resource has no selector",
		},
		"match labels": {
			&metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			"app=web",
			"",
		},
		"match expressions are kept": {
			&metav1.LabelSelector{
				MatchLabels: map[string]string{"app": "web"},
				MatchExpressions: []metav1.LabelSelectorRequirement{{
					Key:      "tier",
					Operator: metav1.LabelSelectorOpIn,
					Values:   []string{"front"},
				}},
			},
			"app=web,tier in (front)",
			"",
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			got, err := selectorFromLabelSelector(testCase.selector)

			if len(testCase.wantErr) != 0 {
				assert.ErrorContains(t, err, testCase.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, testCase.want, got)
		})
	}
}

func TestGetPodsSelector(t *testing.T) {
	t.Parallel()

	objects := []runtime.Object{
		&appsv1.Deployment{
			Name: "web", Namespace: testNamespace,
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			},
		},
		&appsv1.Deployment{
			Name: "no-selector", Namespace: testNamespace,
		},
		&v1.Service{
			Name: "web-svc", Namespace: testNamespace,
			Spec: v1.ServiceSpec{Selector: map[string]string{"app": "web"}},
		},
		&batchv1.CronJob{Name: "nightly", Namespace: testNamespace},
	}

	cases := map[string]struct {
		kind              string
		name              string
		wantNamespace     string
		wantLabelSelector string
		wantFieldSelector string
		wantFilter        bool
		wantErr           string
	}{
		"deployment": {
			kind: "deployment", name: "web",
			wantNamespace: testNamespace, wantLabelSelector: "app=web",
		},
		"deployment without selector": {
			kind: "deployment", name: "no-selector",
			wantErr: "has no selector",
		},
		"missing deployment": {
			kind: "deployment", name: "unknown",
			wantErr: "not found",
		},
		"service": {
			kind: "svc", name: "web-svc",
			wantNamespace: testNamespace, wantLabelSelector: "app=web",
		},
		"missing service": {
			kind: "svc", name: "unknown",
			wantErr: "get service",
		},
		"cronjob": {
			kind: "cj", name: "nightly",
			wantNamespace: testNamespace, wantLabelSelector: "job-name", wantFilter: true,
		},
		"missing cronjob": {
			kind: "cronjob", name: "unknown",
			wantErr: "get cronjob",
		},
		"pod": {
			kind: "pod", name: "web-123",
			wantNamespace: testNamespace, wantFieldSelector: "metadata.name=web-123",
		},
		"pod name is escaped": {
			kind: "pod", name: "web,spec.nodeName=node-1",
			wantNamespace: testNamespace, wantFieldSelector: `metadata.name=web\,spec.nodeName\=node-1`,
		},
		"node": {
			kind: "node", name: "node-1",
			wantNamespace: testNamespace, wantFieldSelector: "spec.nodeName=node-1",
		},
		"namespace defaults to the context one": {
			kind:          "ns",
			wantNamespace: testNamespace,
		},
		"namespace by name": {
			kind: "namespace", name: "other",
			wantNamespace: "other",
		},
		"unhandled kind": {
			kind: "configmap", name: "name",
			wantErr: "unhandled resource type",
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			selector, err := GetPodsSelector(t.Context(), newKube(objects...), testCase.kind, testCase.name)

			if len(testCase.wantErr) != 0 {
				assert.ErrorContains(t, err, testCase.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, testCase.wantNamespace, selector.Namespace)
			assert.Equal(t, testCase.wantLabelSelector, selector.Options.LabelSelector)
			assert.Equal(t, testCase.wantFieldSelector, selector.Options.FieldSelector)
			assert.Equal(t, testCase.wantFilter, selector.Filter != nil)
		})
	}
}

func TestCronJobPodFilter(t *testing.T) {
	t.Parallel()

	cronjob := &batchv1.CronJob{
		Name: "cleaner", Namespace: testNamespace, UID: types.UID("cronjob-uid"),
	}

	owned := &batchv1.Job{
		Name:            "cleaner-1",
		Namespace:       testNamespace,
		OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "cleaner", UID: types.UID("cronjob-uid")}},
	}

	foreign := &batchv1.Job{
		Name:            "other-1",
		Namespace:       testNamespace,
		OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "other", UID: types.UID("other-uid")}},
	}

	podOf := func(jobName string) v1.Pod {
		return v1.Pod{
			Name:            jobName + "-abc",
			Namespace:       testNamespace,
			OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: jobName}},
		}
	}

	cases := map[string]struct {
		pod  v1.Pod
		want bool
	}{
		"pod of an owned job": {
			podOf("cleaner-1"),
			true,
		},
		"pod of a foreign job": {
			podOf("other-1"),
			false,
		},
		"pod of an unknown job": {
			podOf("missing"),
			false,
		},
		"pod without owner": {
			v1.Pod{Name: "standalone", Namespace: testNamespace},
			false,
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			kube := newKube(cronjob, owned, foreign)
			filter := cronJobPodFilter(cronjob)

			assert.Equal(t, testCase.want, filter(t.Context(), kube, testCase.pod))
		})
	}
}

func TestCronJobPodFilterCaches(t *testing.T) {
	t.Parallel()

	cronjob := &batchv1.CronJob{
		Name: "cleaner", Namespace: testNamespace, UID: types.UID("cronjob-uid"),
	}

	job := &batchv1.Job{
		Name:            "cleaner-1",
		Namespace:       testNamespace,
		OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "cleaner", UID: types.UID("cronjob-uid")}},
	}

	clientset := fake.NewClientset(cronjob, job)
	kube := client.New("test", testNamespace, nil, clientset)

	filter := cronJobPodFilter(cronjob)

	pod := v1.Pod{
		Name:            "cleaner-1-abc",
		Namespace:       testNamespace,
		OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "cleaner-1"}},
	}

	for range 5 {
		assert.True(t, filter(t.Context(), kube, pod))
	}

	var jobGets int

	for _, action := range clientset.Actions() {
		if action.Matches("get", "jobs") {
			jobGets++
		}
	}

	assert.Equal(t, 1, jobGets, "the job must be fetched once")
}

func TestListPods(t *testing.T) {
	t.Parallel()

	objects := []runtime.Object{
		&appsv1.Deployment{
			Name: "web", Namespace: testNamespace,
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			},
		},
		&v1.Pod{Name: "web-1", Namespace: testNamespace, Labels: map[string]string{"app": "web"}},
		&v1.Pod{Name: "web-2", Namespace: testNamespace, Labels: map[string]string{"app": "web"}},
		&v1.Pod{Name: "api-1", Namespace: testNamespace, Labels: map[string]string{"app": "api"}},
	}

	pods, err := ListPods(t.Context(), newKube(objects...), "deployment", "web")
	require.NoError(t, err)

	names := make([]string, 0, len(pods))

	for _, pod := range pods {
		names = append(names, pod.Name)
	}

	assert.ElementsMatch(t, []string{"web-1", "web-2"}, names)
}

func TestWatchPodsStopUnblocksFilter(t *testing.T) {
	t.Parallel()

	fakeWatcher := watch.NewFake()
	clientset := fake.NewClientset()

	clientset.PrependWatchReactor("pods", kubetesting.DefaultWatchReactor(fakeWatcher, nil))

	kube := client.New("one", testNamespace, nil, clientset)
	filter := func(context.Context, client.Kube, v1.Pod) bool { return true }

	watcher, err := watchPods(t.Context(), kube, testNamespace, metav1.ListOptions{}, filter)
	require.NoError(t, err)

	// the buffer fills up and one more event is held by the forwarding goroutine, nobody reads
	for range goruntime.NumCPU() + 1 {
		fakeWatcher.Add(&v1.Pod{Name: "web"})
	}

	watcher.Stop()

	timeout := time.After(5 * time.Second)

	for {
		select {
		case _, open := <-watcher.ResultChan():
			if !open {
				return
			}

		case <-timeout:
			require.Fail(t, "result channel is still open after Stop")
		}
	}
}

func TestGetScale(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		kind         string
		reactorErr   error
		wantResource string
		wantErr      string
	}{
		"deploy": {
			"deploy", nil, "deployments", "",
		},
		"deployments": {
			"deployments", nil, "deployments", "",
		},
		"rs": {
			"rs", nil, "replicasets", "",
		},
		"replicaset": {
			"replicaset", nil, "replicasets", "",
		},
		"sts": {
			"sts", nil, "statefulsets", "",
		},
		"statefulsets": {
			"statefulsets", nil, "statefulsets", "",
		},
		"api error": {
			"deploy", errors.New("forbidden"), "deployments", "get deployment scale: forbidden",
		},
		"unhandled kind": {
			"pod", nil, "", "unhandled resource type `pod`",
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			clientset := fake.NewClientset()

			var requested string

			clientset.PrependReactor("get", "*", func(action kubetesting.Action) (bool, runtime.Object, error) {
				if action.GetSubresource() != "scale" {
					return false, nil, nil
				}

				requested = action.GetResource().Resource

				getAction, ok := action.(kubetesting.GetAction)
				require.True(t, ok)

				assert.Equal(t, testNamespace, getAction.GetNamespace())
				assert.Equal(t, "app", getAction.GetName())

				return true, &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: 7}}, testCase.reactorErr
			})

			kube := client.New("test", testNamespace, nil, clientset)

			scale, err := GetScale(t.Context(), kube, testCase.kind, "app")

			assert.Equal(t, testCase.wantResource, requested)

			if len(testCase.wantErr) != 0 {
				assert.ErrorContains(t, err, testCase.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, int32(7), scale.Spec.Replicas)
		})
	}
}

func TestUpdateScale(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		kind         string
		reactorErr   error
		wantResource string
		wantErr      string
	}{
		"deploy": {
			"deploy", nil, "deployments", "",
		},
		"deployments": {
			"deployments", nil, "deployments", "",
		},
		"rs": {
			"rs", nil, "replicasets", "",
		},
		"replicaset": {
			"replicaset", nil, "replicasets", "",
		},
		"sts": {
			"sts", nil, "statefulsets", "",
		},
		"statefulsets": {
			"statefulsets", nil, "statefulsets", "",
		},
		"api error": {
			"sts", errors.New("conflict"), "statefulsets", "update statefulset scale: conflict",
		},
		"unhandled kind": {
			"pod", nil, "", "unhandled resource type `pod`",
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			clientset := fake.NewClientset()

			var (
				updated string
				sent    *autoscalingv1.Scale
			)

			clientset.PrependReactor("update", "*", func(action kubetesting.Action) (bool, runtime.Object, error) {
				if action.GetSubresource() != "scale" {
					return false, nil, nil
				}

				updated = action.GetResource().Resource

				updateAction, ok := action.(kubetesting.UpdateAction)
				require.True(t, ok)

				assert.Equal(t, testNamespace, updateAction.GetNamespace())

				sent, ok = updateAction.GetObject().(*autoscalingv1.Scale)
				require.True(t, ok)

				return true, sent, testCase.reactorErr
			})

			kube := client.New("test", testNamespace, nil, clientset)
			scale := &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: 5}}

			err := UpdateScale(t.Context(), kube, testCase.kind, "app", scale)

			assert.Equal(t, testCase.wantResource, updated)

			if len(testCase.wantErr) != 0 {
				assert.ErrorContains(t, err, testCase.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, scale, sent)
		})
	}
}
