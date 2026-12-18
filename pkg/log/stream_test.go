package log

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
)

func TestStreamSetAdd(t *testing.T) {
	t.Parallel()

	instance := newStreamSet()

	first, ok := instance.add(t.Context(), types.UID("pod-1"), "app")
	require.True(t, ok)
	require.NotNil(t, first)

	_, ok = instance.add(t.Context(), types.UID("pod-1"), "app")
	assert.False(t, ok, "the same container must not be streamed twice")

	second, ok := instance.add(t.Context(), types.UID("pod-1"), "sidecar")
	require.True(t, ok, "each container of a pod has its own stream")
	require.NotNil(t, second)

	_, ok = instance.add(t.Context(), types.UID("pod-2"), "app")
	assert.True(t, ok)
}

func TestStreamSetCancelPod(t *testing.T) {
	t.Parallel()

	instance := newStreamSet()

	appCtx, ok := instance.add(t.Context(), types.UID("pod-1"), "app")
	require.True(t, ok)

	sidecarCtx, ok := instance.add(t.Context(), types.UID("pod-1"), "sidecar")
	require.True(t, ok)

	otherCtx, ok := instance.add(t.Context(), types.UID("pod-2"), "app")
	require.True(t, ok)

	instance.cancelPod(types.UID("pod-1"))

	require.Error(t, appCtx.Err(), "every container of the pod is cancelled")
	require.Error(t, sidecarCtx.Err())
	require.NoError(t, otherCtx.Err(), "other pods are untouched")

	assert.NotPanics(t, func() {
		instance.cancelPod(types.UID("pod-1"))
	}, "nothing is left to cancel")

	_, ok = instance.add(t.Context(), types.UID("pod-1"), "app")
	assert.True(t, ok, "a cancelled stream can be opened again")
}

func TestStreamSetRemove(t *testing.T) {
	t.Parallel()

	instance := newStreamSet()

	streamCtx, ok := instance.add(t.Context(), types.UID("pod-1"), "app")
	require.True(t, ok)

	instance.remove(types.UID("pod-1"), "app")

	require.Error(t, streamCtx.Err(), "removing cancels the stream")

	assert.NotPanics(t, func() {
		instance.remove(types.UID("pod-1"), "app")
	}, "removing twice is a no-op")
}

func TestStreamSetTerminal(t *testing.T) {
	t.Parallel()

	instance := newStreamSet()

	instance.markTerminal(types.UID("pod-1"))

	assert.False(t, instance.claimStream(types.UID("pod-1"), false), "a terminal pod is not streamed again")
	assert.True(t, instance.claimStream(types.UID("pod-2"), false))
}

func TestStreamSetClaimStream(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		liveStream   bool
		isTerminated bool
		want         bool
		wantAgain    bool
	}{
		"running pod": {
			want: true, wantAgain: true,
		},
		"finished pod without stream is read once": {
			isTerminated: true, want: true,
		},
		"finished pod keeps its live stream to the end": {
			liveStream: true, isTerminated: true,
		},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			instance := newStreamSet()
			pod := types.UID("pod-1")

			var streamCtx context.Context

			if testCase.liveStream {
				var ok bool

				streamCtx, ok = instance.add(t.Context(), pod, "app")
				require.True(t, ok)
			}

			assert.Equal(t, testCase.want, instance.claimStream(pod, testCase.isTerminated))
			assert.Equal(t, testCase.wantAgain, instance.claimStream(pod, testCase.isTerminated))

			if streamCtx != nil {
				assert.NoError(t, streamCtx.Err(), "the live stream is not cancelled")
			}
		})
	}
}

func TestStreamSetConcurrently(t *testing.T) {
	t.Parallel()

	instance := newStreamSet()

	var waitGroup sync.WaitGroup

	var added sync.Map

	for index := range 16 {
		waitGroup.Go(func() {
			pod := types.UID("pod-" + string(rune('a'+index%4)))

			if _, ok := instance.add(t.Context(), pod, "app"); ok {
				added.Store(index, true)
			}

			instance.markTerminal(pod)
			instance.cancelPod(pod)
		})
	}

	waitGroup.Wait()

	var count int

	added.Range(func(_, _ any) bool {
		count++

		return true
	})

	assert.LessOrEqual(t, count, 16)
	assert.NotZero(t, count)
}
