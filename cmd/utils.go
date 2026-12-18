package cmd

import (
	"context"
	"fmt"
	"os/signal"
	"regexp"
	"strings"
	"syscall"

	"github.com/ViBiOh/kmux/pkg/resource"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var (
	podTemplateKinds = []string{"cronjobs", "daemonsets", "deployments", "jobs", "pods", "replicasets", "statefulsets"}
	logKinds         = []string{"cronjobs", "daemonsets", "deployments", "jobs", "namespaces", "nodes", "pods", "services"}
	forwardKinds     = []string{"daemonsets", "deployments", "pods", "services", "statefulsets"}
	restartKinds     = []string{"daemonsets", "deployments", "jobs", "statefulsets"}
	scaleKinds       = []string{"deployments", "replicasets", "statefulsets"}
)

func commandContext(cmd *cobra.Command) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
}

func resourceCompletion(kinds ...string) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		switch len(args) {
		case 0:
			return kinds, cobra.ShellCompDirectiveNoFileComp

		case 1:
			lister, err := resource.ListerFor(args[0])
			if err != nil {
				return nil, cobra.ShellCompDirectiveError
			}

			kubeClients, err := getKubernetesClient(stringSliceSetting("context"))
			if err != nil {
				return nil, cobra.ShellCompDirectiveError
			}

			return listCommonObjects(cmd.Context(), kubeClients, viper.GetString("namespace"), allNamespace, lister), cobra.ShellCompDirectiveNoFileComp

		default:
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
	}
}

func checkSingleNamespace(cmd *cobra.Command) error {
	if allNamespace {
		return fmt.Errorf("`%s` needs a namespace, it cannot run with `--all-namespaces`", cmd.Name())
	}

	return nil
}

func compileContainerFilter(filter string) (*regexp.Regexp, error) {
	if len(filter) == 0 {
		return nil, nil
	}

	containerRegexp, err := regexp.Compile(filter)
	if err != nil {
		return nil, fmt.Errorf("compile container filter: %w", err)
	}

	return containerRegexp, nil
}

// stringSliceSetting splits values on commas, because a slice read from the environment is only
// split on spaces while the same flag on the command line is split on commas.
func stringSliceSetting(key string) []string {
	return splitValues(viper.GetStringSlice(key))
}

func splitValues(values []string) []string {
	var parts []string

	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			if len(part) != 0 {
				parts = append(parts, part)
			}
		}
	}

	return parts
}
