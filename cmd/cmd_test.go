package cmd

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ViBiOh/kmux/pkg/client"
	"github.com/ViBiOh/kmux/pkg/resource"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const testNamespace = "default"

func deployment(name, namespace string) *appsv1.Deployment {
	return &appsv1.Deployment{Name: name, Namespace: namespace}
}

func TestParsePorts(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		rawPort    string
		wantLocal  uint64
		wantRemote string
		wantErr    string
	}{
		"single port": {
			"8080",
			8080, "8080", "",
		},
		"local and remote": {
			"8080:80",
			8080, "80", "",
		},
		"named remote port": {
			"8080:http",
			8080, "http", "",
		},
		"non numeric local port": {
			"http",
			0, "", "invalid local port",
		},
		"non numeric local port with a remote one": {
			"http:80",
			0, "", "invalid local port",
		},
		"empty remote port": {
			"8080:",
			0, "", "invalid remote port",
		},
		"random local port": {
			"0:80",
			0, "80", "",
		},
		"out of range remote port": {
			"8080:70000",
			0, "", "invalid remote port",
		},
		"zero remote port": {
			"8080:0",
			0, "", "invalid remote port",
		},
		"negative remote port": {
			"8080:-1",
			0, "", "invalid remote port",
		},
		"leading zero remote port is normalized": {
			"8080:080",
			8080, "80", "",
		},
		"signed remote port is normalized": {
			"8080:+80",
			8080, "80", "",
		},
		"invalid remote port name": {
			"8080:Http_Port",
			0, "", "invalid remote port",
		},
		"out of range port": {
			"70000",
			0, "", "invalid local port",
		},
		"empty": {
			"",
			0, "", "invalid local port",
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			local, remote, err := parsePorts(testCase.rawPort)

			if len(testCase.wantErr) != 0 {
				assert.ErrorContains(t, err, testCase.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, testCase.wantLocal, local)
			assert.Equal(t, testCase.wantRemote, remote)
		})
	}
}

func TestScaledReplicas(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		current int32
		factor  float64
		want    int32
		wantErr bool
	}{
		"double": {
			2, 2, 4, false,
		},
		"half rounds up": {
			3, 0.5, 2, false,
		},
		"fifty percent more": {
			2, 1.5, 3, false,
		},
		"same factor keeps the count": {
			3, 1, 3, false,
		},
		"down to zero": {
			5, 0, 0, false,
		},
		"from zero starts at one": {
			0, 1, 1, false,
		},
		"from zero doubles from one": {
			0, 2, 2, false,
		},
		"small factor keeps at least one": {
			1, 0.1, 1, false,
		},
		"overflow": {
			math.MaxInt32, 2, 0, true,
		},
		"huge factor": {
			2, 1e300, 0, true,
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			got, err := scaledReplicas(testCase.current, testCase.factor)

			if testCase.wantErr {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, testCase.want, got)
		})
	}
}

// TestCompileContainerFilter is not parallel, it sets the shared container flag.
func TestCompileContainerFilter(t *testing.T) {
	t.Cleanup(func() {
		container = ""
		containerRegexp = nil
	})

	cases := map[string]struct {
		container string
		wantNil   bool
		wantErr   string
	}{
		"no filter": {
			"", true, "",
		},
		"valid regexp": {
			"^app$", false, "",
		},
		"invalid regexp": {
			"[", true, "compile container filter",
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			container = testCase.container

			err := compileContainerFilter()

			if len(testCase.wantErr) != 0 {
				require.ErrorContains(t, err, testCase.wantErr)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, testCase.wantNil, containerRegexp == nil)
		})
	}
}

func TestVersion(t *testing.T) {
	t.Parallel()

	assert.NotEmpty(t, version(), "a version is always printed")
}

func TestGetNamespace(t *testing.T) {
	t.Parallel()

	kube := client.New("test", "from-context", nil, nil)

	cases := map[string]struct {
		namespace    string
		allNamespace bool
		want         string
	}{
		"explicit namespace": {
			"asked", false, "asked",
		},
		"context namespace": {
			"", false, "from-context",
		},
		"all namespaces": {
			"", true, "",
		},
		"explicit namespace wins over all namespaces": {
			"asked", true, "asked",
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, testCase.want, getNamespace(kube, testCase.namespace, testCase.allNamespace))
		})
	}
}

func TestListObjects(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		clients client.Array
		want    []string
	}{
		"no client": {
			nil,
			[]string{},
		},
		"single cluster": {
			client.Array{
				client.New("one", testNamespace, nil, fake.NewClientset(deployment("web", testNamespace), deployment("api", testNamespace))),
			},
			[]string{"api", "web"},
		},
		"only what every cluster has": {
			client.Array{
				client.New("one", testNamespace, nil, fake.NewClientset(deployment("web", testNamespace), deployment("api", testNamespace))),
				client.New("two", testNamespace, nil, fake.NewClientset(deployment("web", testNamespace), deployment("batch", testNamespace))),
			},
			[]string{"web"},
		},
		"nothing in common": {
			client.Array{
				client.New("one", testNamespace, nil, fake.NewClientset(deployment("web", testNamespace))),
				client.New("two", testNamespace, nil, fake.NewClientset(deployment("api", testNamespace))),
			},
			[]string{},
		},
		"a cluster without any object": {
			client.Array{
				client.New("one", testNamespace, nil, fake.NewClientset(deployment("web", testNamespace))),
				client.New("two", testNamespace, nil, fake.NewClientset()),
			},
			[]string{},
		},
	}

	lister, err := resource.ListerFor("deployments")
	require.NoError(t, err)

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, testCase.want, listCommonObjects(t.Context(), testCase.clients, testNamespace, false, lister))
		})
	}
}

func TestListObjectsTimeout(t *testing.T) {
	t.Parallel()

	kubeClients := client.Array{client.New("one", testNamespace, nil, fake.NewClientset())}

	var (
		deadline    time.Time
		hasDeadline bool
	)

	listCommonObjects(t.Context(), kubeClients, testNamespace, false, func(ctx context.Context, _ client.Kube, _ string) ([]string, error) {
		deadline, hasDeadline = ctx.Deadline()

		return nil, nil
	})

	require.True(t, hasDeadline)
	assert.WithinDuration(t, time.Now().Add(completionTimeout), deadline, time.Second)
}

// TestCompleteContext is not parallel, it sets the environment and the shared kubeconfig flag.
func TestCompleteContext(t *testing.T) {
	writeConfig := func(name string, contexts ...string) string {
		content := "apiVersion: v1\nkind: Config\ncontexts:\n"

		for _, contextName := range contexts {
			content += "- name: " + contextName + "\n  context:\n    cluster: cluster\n    user: user\n"
		}

		path := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

		return path
	}

	first := writeConfig("first", "alpha", "beta")
	second := writeConfig("second", "gamma")

	cases := map[string]struct {
		envConfig  string
		flagConfig string
		want       []string
	}{
		"from the environment": {
			first, "", []string{"alpha", "beta"},
		},
		"from the flag": {
			"", second, []string{"gamma"},
		},
		"from several files in the flag": {
			"", first + string(filepath.ListSeparator) + second, []string{"alpha", "beta", "gamma"},
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Setenv("KUBECONFIG", testCase.envConfig)
			viper.Set("kubeconfig", testCase.flagConfig)

			defer viper.Set("kubeconfig", "")

			got, directive := completeContext(nil, nil, "")

			assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
			assert.ElementsMatch(t, testCase.want, got)
		})
	}
}

func TestSplitValues(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		values []string
		want   []string
	}{
		"none": {
			nil,
			nil,
		},
		"from flags": {
			[]string{"level", "severity"},
			[]string{"level", "severity"},
		},
		"comma separated from the environment": {
			[]string{"level,severity"},
			[]string{"level", "severity"},
		},
		"mixed and empty parts": {
			[]string{"level,", ",severity", "status"},
			[]string{"level", "severity", "status"},
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, testCase.want, splitValues(testCase.values))
		})
	}
}

func TestSettingsFromEnvironment(t *testing.T) {
	getString := func(key string) any { return viper.GetString(key) }
	getSlice := func(key string) any { return stringSliceSetting(key) }

	cases := map[string]struct {
		get   func(string) any
		want  any
		env   string
		value string
		key   string
	}{
		"kebab case flag": {
			getString, "red",
			"KMUX_GREP_COLOR", "red", "grep-color",
		},
		"comma separated list": {
			getSlice,
			[]string{"level", "severity"},
			"KMUX_LEVEL_KEYS", "level,severity", "level-keys",
		},
		"restart user": {
			getString, "alice",
			"KMUX_USER", "alice", "user",
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Setenv(testCase.env, testCase.value)

			assert.Equal(t, testCase.want, testCase.get(testCase.key))
		})
	}
}

func TestHasLogTarget(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		args     []string
		selector map[string]string
		want     bool
	}{
		"type and name": {
			[]string{"deploy", "web"},
			nil,
			true,
		},
		"labels only": {
			nil,
			map[string]string{"app": "web"},
			true,
		},
		"current namespace": {
			[]string{"namespace"},
			nil,
			true,
		},
		"type without name": {
			[]string{"deploy"},
			nil,
			false,
		},
		"nothing": {
			nil,
			nil,
			false,
		},
		"too many arguments": {
			[]string{"deploy", "web", "api"},
			nil,
			false,
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, testCase.want, hasLogTarget(testCase.args, testCase.selector))
		})
	}
}

func TestWaitForJobDeletion(t *testing.T) {
	t.Parallel()

	jobs := schema.GroupResource{Group: "batch", Resource: "jobs"}

	cases := map[string]struct {
		errs    []error
		wantErr string
	}{
		"deleted": {
			[]error{apierrors.NewNotFound(jobs, "batch")},
			"",
		},
		"transient error then deleted": {
			[]error{apierrors.NewInternalError(errors.New("etcd timeout")), apierrors.NewNotFound(jobs, "batch")},
			"",
		},
		"forbidden stops polling": {
			[]error{apierrors.NewForbidden(jobs, "batch", errors.New("denied"))},
			"get job",
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int64

			clientset := fake.NewClientset()
			clientset.PrependReactor("get", "jobs", func(_ k8stesting.Action) (bool, runtime.Object, error) {
				call := int(calls.Add(1)) - 1

				return true, nil, testCase.errs[min(call, len(testCase.errs)-1)]
			})

			err := waitForJobDeletion(t.Context(), client.New("test", testNamespace, nil, clientset), "batch")

			if len(testCase.wantErr) != 0 {
				require.ErrorContains(t, err, testCase.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, int64(len(testCase.errs)), calls.Load())
		})
	}
}
