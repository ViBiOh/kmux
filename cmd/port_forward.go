package cmd

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/ViBiOh/kmux/pkg/forward"
	"github.com/ViBiOh/kmux/pkg/output"
	"github.com/ViBiOh/kmux/pkg/tcpool"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/validation"
)

var limiter uint

var portForwardCmd = &cobra.Command{
	Use:               "port-forward TYPE NAME [local_port:]remote_port",
	Aliases:           []string{"forward"},
	Short:             "Port forward to pods of a resource",
	ValidArgsFunction: resourceCompletion(forwardKinds...),
	Args:              cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkSingleNamespace(cmd); err != nil {
			return err
		}

		kind := args[0]
		name := args[1]

		localPort, remotePort, err := parsePorts(args[2])
		if err != nil {
			return err
		}

		ctx, cancel := commandContext(cmd)
		defer cancel()

		var pool *tcpool.Pool

		if !dryRun {
			pool = tcpool.New()

			if err := pool.Listen(ctx, localPort); err != nil {
				return fmt.Errorf("listen locally: %w", err)
			}

			go pool.Serve(ctx)

			output.Std("", "Listening tcp on %s", pool.Addr())
		}

		forwarder := forward.NewForwarder(kind, name, remotePort, pool, limiter).
			WithDryRun(dryRun)

		err = clients.Execute(ctx, forwarder.Forward)

		cancel()

		if pool != nil {
			<-pool.Done()
		}

		return err
	},
}

func parsePorts(rawPort string) (uint64, string, error) {
	local, remote, hasLocal := strings.Cut(rawPort, ":")
	if !hasLocal {
		remote = local
	}

	localPort, err := strconv.ParseUint(local, 10, 16)
	if err != nil {
		return 0, "", fmt.Errorf("invalid local port `%s`", local)
	}

	remotePort, err := normalizeRemotePort(remote)
	if err != nil {
		return 0, "", err
	}

	return localPort, remotePort, nil
}

func normalizeRemotePort(remote string) (string, error) {
	numericPort, err := strconv.Atoi(remote)
	if err != nil {
		return remote, remotePortError(remote, validation.IsValidPortName(remote))
	}

	return strconv.Itoa(numericPort), remotePortError(remote, validation.IsValidPortNum(numericPort))
}

func remotePortError(remote string, issues []string) error {
	if len(issues) == 0 {
		return nil
	}

	return fmt.Errorf("invalid remote port `%s`: %s", remote, strings.Join(issues, ", "))
}

func initPortForward() {
	flags := portForwardCmd.Flags()

	flags.BoolVarP(&dryRun, "dry-run", "d", false, "Dry-run, print only pods")
	flags.UintVarP(&limiter, "limit", "", 0, "Limit forward to only n pods")
}
