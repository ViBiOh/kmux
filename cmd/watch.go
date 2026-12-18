package cmd

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ViBiOh/kmux/pkg/client"
	"github.com/ViBiOh/kmux/pkg/output"
	"github.com/ViBiOh/kmux/pkg/resource"
	"github.com/ViBiOh/kmux/pkg/table"
	"github.com/fatih/color"
	"github.com/spf13/cobra"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/duration"
)

const noneValue = "<none>"

type watchPod struct {
	ContextName string `json:"context_name"`
	v1.Pod      `json:"pod"`
}

var (
	outputFormat    string
	showLabels      bool
	showAnnotations bool
	labelColumns    []string
)

func initWatch() {
	flags := watchCmd.Flags()

	flags.StringVarP(&outputFormat, "output", "o", "", "Output format. One of: (wide)")
	flags.StringToStringVarP(&labelsSelector, "selector", "l", nil, "Labels to filter pods")
	flags.BoolVarP(&showLabels, "show-labels", "", false, "Show all labels as the last column")
	flags.BoolVarP(&showAnnotations, "show-annotations", "", false, "Show all annotations as the last column (after labels if both asked)")
	flags.StringSliceVarP(&labelColumns, "label-columns", "L", nil, "Labels that are going to be presented as columns")
}

var watchCmd = &cobra.Command{
	Use:   "watch",
	Short: "Get all pods in the namespace",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := commandContext(cmd)
		defer cancel()

		watchTable := initWatchTable()
		initialsPodsHash := displayInitialPods(ctx, watchTable)

		return clients.Execute(ctx, func(ctx context.Context, kube client.Kube) error {
			watcher, err := resource.WatchPods(ctx, kube, "namespace", kube.Namespace, labelsSelector, false)
			if err != nil {
				return fmt.Errorf("watch pods: %w", err)
			}

			defer watcher.Stop()

			for event := range watcher.ResultChan() {
				pod, ok := event.Object.(*v1.Pod)
				if !ok {
					continue
				}

				if initialsPodsHash[string(pod.UID)+"/"+pod.ResourceVersion] {
					continue
				}

				outputWatch(watchTable, kube.Name, *pod)
			}

			return nil
		})
	},
}

func initWatchTable() *table.Table {
	defaultWidths := []uint64{
		45, 5, 9, 6, 14,
	}
	content := []table.Cell{
		table.NewCell("NAME"),
		table.NewCell("READY"),
		table.NewCell("PHASE"),
		table.NewCell("AGE"),
		table.NewCell("RESTARTS"),
	}

	if allNamespace {
		defaultWidths = append([]uint64{15}, defaultWidths...)
		content = append([]table.Cell{table.NewCell("NAMESPACE")}, content...)
	}

	if len(clients) > 0 && len(clients[0].Name) != 0 {
		var maxContextWidth uint64
		for _, c := range clients {
			if w := uint64(len(c.Name)); w > maxContextWidth {
				maxContextWidth = w
			}
		}

		defaultWidths = append([]uint64{maxContextWidth}, defaultWidths...)
		content = append([]table.Cell{table.NewCell("CONTEXT")}, content...)
	}

	if outputFormat == "wide" {
		defaultWidths = append(defaultWidths, 12, 12, 14, 15)
		content = append(
			content,
			table.NewCell("IP"),
			table.NewCell("NODE"),
			table.NewCell("NOMINATED NODE"),
			table.NewCell("READINESS GATES"),
		)
	}

	for _, label := range labelColumns {
		defaultWidths = append(defaultWidths, 12)
		content = append(content, table.NewCell(strings.ToUpper(path.Base(label))))
	}

	if showLabels {
		defaultWidths = append(defaultWidths, 12)
		content = append(content, table.NewCell("LABELS"))
	}

	if showAnnotations {
		defaultWidths = append(defaultWidths, 12)
		content = append(content, table.NewCell("ANNOTATIONS"))
	}

	watchTable := table.New(defaultWidths)
	output.Std("", "%s", watchTable.Format(content))

	return watchTable
}

func displayInitialPods(ctx context.Context, watchTable *table.Table) map[string]bool {
	var listPods []watchPod

	initialPods := make(chan watchPod, 4)
	done := make(chan struct{})

	go func() {
		defer close(done)

		for pod := range initialPods {
			listPods = append(listPods, pod)
		}
	}()

	_ = clients.Execute(ctx, func(ctx context.Context, kube client.Kube) error {
		watcher, err := resource.WatchPods(ctx, kube, "namespace", kube.Namespace, labelsSelector, true)
		if err != nil {
			return fmt.Errorf("watch pods: %w", err)
		}

		defer watcher.Stop()

		for event := range watcher.ResultChan() {
			pod, ok := event.Object.(*v1.Pod)
			if !ok {
				continue
			}

			initialPods <- watchPod{
				Pod:         *pod,
				ContextName: kube.Name,
			}
		}

		return nil
	})

	close(initialPods)
	<-done

	slices.SortStableFunc(listPods, comparePodsByAge)

	initialsPodsHash := make(map[string]bool)

	for _, pod := range listPods {
		initialsPodsHash[string(pod.UID)+"/"+pod.ResourceVersion] = true
		outputWatch(watchTable, pod.ContextName, pod.Pod)
	}

	return initialsPodsHash
}

func comparePodsByAge(a, b watchPod) int {
	aStart, bStart := a.Status.StartTime, b.Status.StartTime

	switch {
	case aStart == nil && bStart == nil:
		return 0
	case aStart == nil:
		return 1
	case bStart == nil:
		return -1
	default:
		return aStart.Compare(bStart.Time)
	}
}

func outputWatch(watchTable *table.Table, contextName string, pod v1.Pod) {
	var content []table.Cell

	if len(contextName) != 0 {
		content = append(content, table.NewCellColor(contextName, output.Blue))
	}

	if allNamespace {
		content = append(content, table.NewCell(pod.Namespace))
	}

	phase, ready, total, restart, lastRestartDate := getPodStatus(pod)

	var since string
	if pod.Status.StartTime != nil {
		since = duration.HumanDuration(time.Since(pod.Status.StartTime.Time))
	}

	var restartText string
	if restart > 0 {
		restartText = strconv.FormatUint(uint64(restart), 10)

		if !lastRestartDate.IsZero() {
			restartText += fmt.Sprintf(" (%s ago)", duration.HumanDuration(time.Since(lastRestartDate)))
		}
	}

	var readyColor *color.Color
	if ready != uint(total) {
		readyColor = output.Yellow
	} else {
		readyColor = output.Green
	}

	content = append(
		content,
		table.NewCell(pod.Name),
		table.NewCellColor(fmt.Sprintf("%d/%d", ready, total), readyColor),
		getPhaseCell(phase),
		table.NewCell(since),
		table.NewCellColor(restartText, output.Magenta),
	)

	if outputFormat == "wide" {
		podIP, node, nominatedNode, readinessGates := getPodWide(pod)
		content = append(
			content,
			table.NewCell(podIP),
			table.NewCell(node),
			table.NewCell(nominatedNode),
			table.NewCell(readinessGates),
		)
	}

	for _, label := range labelColumns {
		content = append(content, table.NewCell(pod.GetLabels()[label]))
	}

	if showLabels {
		content = append(content, table.NewCell(mapAsString(pod.GetLabels())))
	}

	if showAnnotations {
		content = append(content, table.NewCell(mapAsString(pod.GetAnnotations())))
	}

	output.Std("", "%s", watchTable.Format(content))
}

func getPhaseCell(phase string) table.Cell {
	switch phase {
	case string(v1.PodRunning), string(v1.PodSucceeded), "Completed":
		return table.NewCellColor(phase, output.Green)
	case string(v1.PodFailed), "CrashLoopBackOff", "ImagePullBackOff", "Error":
		return table.NewCellColor(phase, output.Red)
	case string(v1.PodPending), "ContainerCreating":
		return table.NewCellColor(phase, output.Cyan)
	case "Terminated", "Terminating":
		return table.NewCellColor(phase, output.Blue)
	default:
		return table.NewCellColor(phase, output.Yellow)
	}
}

func mapAsString(labels map[string]string) string {
	values := make([]string, len(labels))

	var index int
	for key, value := range labels {
		values[index] = fmt.Sprintf("%s=%s", key, value)
		index++
	}

	slices.Sort(values)

	return strings.Join(values, ",")
}

// from https://github.com/kubernetes/kubernetes/blob/v1.32.3/pkg/printers/internalversion/printers.go#L865

func IsRestartableInitContainer(initContainer *v1.Container) bool {
	if initContainer == nil || initContainer.RestartPolicy == nil {
		return false
	}

	return *initContainer.RestartPolicy == v1.ContainerRestartPolicyAlways
}

func getPodStatus(pod v1.Pod) (string, uint, int, uint, time.Time) {
	var ready, restart, restartableInitRestart uint

	total := len(pod.Spec.Containers)
	lastRestartDate := metav1.NewTime(time.Time{})
	lastRestartableInitRestartDate := metav1.NewTime(time.Time{})

	reason := string(pod.Status.Phase)
	if pod.Status.Reason != "" {
		reason = pod.Status.Reason
	}

	var initializing bool

	initContainers := make(map[string]*v1.Container)

	for i := range pod.Spec.InitContainers {
		initContainers[pod.Spec.InitContainers[i].Name] = &pod.Spec.InitContainers[i]

		if IsRestartableInitContainer(&pod.Spec.InitContainers[i]) {
			total++
		}
	}

	for i, container := range pod.Status.InitContainerStatuses {
		restart += uint(container.RestartCount)
		lastRestartDate = latestTermination(lastRestartDate, container)

		isSidecar := IsRestartableInitContainer(initContainers[container.Name])

		if isSidecar {
			restartableInitRestart += uint(container.RestartCount)
			lastRestartableInitRestartDate = latestTermination(lastRestartableInitRestartDate, container)
		}

		switch {
		case container.State.Terminated != nil && container.State.Terminated.ExitCode == 0:
			continue

		case isSidecar && container.Started != nil && *container.Started:
			if container.Ready {
				ready++
			}

			continue

		case container.State.Terminated != nil:
			if len(container.State.Terminated.Reason) == 0 {
				if container.State.Terminated.Signal != 0 {
					reason = fmt.Sprintf("Init:Signal:%d", container.State.Terminated.Signal)
				} else {
					reason = fmt.Sprintf("Init:ExitCode:%d", container.State.Terminated.ExitCode)
				}
			} else {
				reason = "Init:" + container.State.Terminated.Reason
			}

			initializing = true

		case container.State.Waiting != nil && len(container.State.Waiting.Reason) > 0 && container.State.Waiting.Reason != "PodInitializing":
			reason = "Init:" + container.State.Waiting.Reason
			initializing = true

		default:
			reason = fmt.Sprintf("Init:%d/%d", i, len(pod.Spec.InitContainers))
			initializing = true
		}

		break
	}

	if !initializing || hasPodCondition(pod.Status.Conditions, v1.PodInitialized) {
		restart = restartableInitRestart
		lastRestartDate = lastRestartableInitRestartDate

		var (
			hasRunning bool
			exitCode   int32
		)

		for _, container := range slices.Backward(pod.Status.ContainerStatuses) {
			restart += uint(container.RestartCount)
			lastRestartDate = latestTermination(lastRestartDate, container)

			var (
				containerReason   string
				containerExitCode int32
			)

			if container.State.Waiting != nil && container.State.Waiting.Reason != "" {
				containerReason = container.State.Waiting.Reason
			} else if container.State.Terminated != nil && container.State.Terminated.Reason != "" {
				containerReason = container.State.Terminated.Reason
				containerExitCode = container.State.Terminated.ExitCode
			} else if container.State.Terminated != nil && container.State.Terminated.Reason == "" {
				if container.State.Terminated.Signal != 0 {
					containerReason = fmt.Sprintf("Signal:%d", container.State.Terminated.Signal)
				} else {
					containerReason = fmt.Sprintf("ExitCode:%d", container.State.Terminated.ExitCode)
				}
			} else if container.Ready && container.State.Running != nil {
				hasRunning = true
				ready++
			}

			if exitCode == 0 && len(containerReason) > 0 {
				reason = containerReason
				exitCode = containerExitCode
			}
		}

		if reason == "Completed" && hasRunning {
			if hasPodCondition(pod.Status.Conditions, v1.PodReady) {
				reason = "Running"
			} else {
				reason = "NotReady"
			}
		}
	}

	// kubernetes sets this reason on pods of an unreachable node, the constant
	// is named NodeUnreachablePodReason but its value is `NodeLost`
	if pod.DeletionTimestamp != nil && pod.Status.Reason == "NodeLost" {
		reason = "Unknown"
	} else if pod.DeletionTimestamp != nil {
		reason = "Terminating"
	}

	return reason, ready, total, restart, lastRestartDate.Time
}

func latestTermination(current metav1.Time, status v1.ContainerStatus) metav1.Time {
	if status.LastTerminationState.Terminated == nil {
		return current
	}

	finishedAt := status.LastTerminationState.Terminated.FinishedAt
	if current.Before(&finishedAt) {
		return finishedAt
	}

	return current
}

func getPodWide(pod v1.Pod) (string, string, string, string) {
	nodeName := pod.Spec.NodeName
	nominatedNodeName := pod.Status.NominatedNodeName

	var podIP string

	if len(pod.Status.PodIPs) > 0 {
		podIP = pod.Status.PodIPs[0].IP
	}

	if podIP == "" {
		podIP = noneValue
	}

	if nodeName == "" {
		nodeName = noneValue
	}

	if nominatedNodeName == "" {
		nominatedNodeName = noneValue
	}

	readinessGates := noneValue
	if len(pod.Spec.ReadinessGates) > 0 {
		readinessGates = fmt.Sprintf("%d/%d", getTrueReadyConditions(pod.Spec.ReadinessGates, pod.Status.Conditions), len(pod.Spec.ReadinessGates))
	}

	return podIP, nodeName, nominatedNodeName, readinessGates
}

func getTrueReadyConditions(gates []v1.PodReadinessGate, conditions []v1.PodCondition) uint {
	var ready uint

	for _, readinessGate := range gates {
		conditionType := readinessGate.ConditionType

		for _, condition := range conditions {
			if condition.Type == conditionType {
				if condition.Status == v1.ConditionTrue {
					ready++
				}

				break
			}
		}
	}

	return ready
}

func hasPodCondition(conditions []v1.PodCondition, conditionType v1.PodConditionType) bool {
	for _, condition := range conditions {
		if condition.Type == conditionType && condition.Status == v1.ConditionTrue {
			return true
		}
	}

	return false
}
