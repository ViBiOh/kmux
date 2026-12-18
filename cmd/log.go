package cmd

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ViBiOh/kmux/pkg/log"
	"github.com/ViBiOh/kmux/pkg/output"
	"github.com/ViBiOh/kmux/pkg/resource"
	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var (
	dryRun    bool
	rawOutput bool

	noFollow bool

	since          time.Duration
	labelsSelector map[string]string

	logFilters []string
	invertGrep bool
)

var logCmd = &cobra.Command{
	Use:               "log TYPE NAME",
	Aliases:           []string{"logs"},
	Short:             "Get logs of a given resource",
	ValidArgsFunction: resourceCompletion(logKinds...),
	RunE: func(cmd *cobra.Command, args []string) error {
		if !hasLogTarget(args, labelsSelector) {
			return errors.New("either labels, `TYPE NAME` or a namespace must be specified")
		}

		ctx, cancel := commandContext(cmd)
		defer cancel()

		containerRegexp, err := compileContainerFilter(containerFilter)
		if err != nil {
			return err
		}

		logRegexes := make([]*regexp.Regexp, len(logFilters))

		for index, logFilter := range logFilters {
			logRegex, err := regexp.Compile(logFilter)
			if err != nil {
				return fmt.Errorf("compile log filter `%s`: %w", logFilter, err)
			}

			logRegexes[index] = logRegex
		}

		var logColorFilter *color.Color

		if grepColor := viper.GetString("grep-color"); len(grepColor) != 0 {
			if logColorFilter = log.ColorFromName(strings.ToLower(grepColor)); logColorFilter == nil {
				return fmt.Errorf("unknown color `%s`, expected one of %s", grepColor, strings.Join(log.ColorNames(), ", "))
			}
		}

		jsonColorKeys := slices.Concat(stringSliceSetting("level-keys"), stringSliceSetting("status-code-keys"))

		var kind, name string

		if len(args) > 1 {
			kind = args[0]
			name = args[1]
		}

		logger := log.NewLogger(kind, name, labelsSelector, since).
			WithDryRun(dryRun).
			WithContainerRegexp(containerRegexp).
			WithNoFollow(noFollow).
			WithLogRegexes(logRegexes).
			WithInvertRegexp(invertGrep).
			WithColorFilter(logColorFilter).
			WithJSONColorKeys(jsonColorKeys).
			WithRawOutput(rawOutput)

		return clients.Execute(ctx, logger.Log)
	},
}

func hasLogTarget(args []string, selector map[string]string) bool {
	switch {
	case len(args) == 2, len(selector) != 0:
		return true

	case len(args) == 1:
		return resource.IsNamespace(args[0])

	default:
		return false
	}
}

func initLog() {
	flags := logCmd.Flags()

	flags.DurationVarP(&since, "since", "s", time.Hour, "Display logs since given duration")
	flags.StringVarP(&containerFilter, "container", "c", "", "Filter container's name by regexp, default to all containers")

	flags.BoolVarP(&dryRun, "dry-run", "d", false, "Dry-run, print only pods")
	flags.BoolVarP(&rawOutput, "raw-output", "r", false, "Raw output, don't print context or pod prefixes")

	flags.BoolVar(&noFollow, "no-follow", false, "Don't follow logs")

	flags.StringToStringVarP(&labelsSelector, "selector", "l", nil, "Labels to filter pods")

	flags.StringArrayVarP(&logFilters, "grep", "g", nil, "Regexp to filter log")
	flags.BoolVarP(&invertGrep, "invert-match", "v", false, "Invert regexp filter matching")

	flags.String("grep-color", "", "Get logs only above given color (red > yellow > white > green)")

	if err := viper.BindPFlag("grep-color", flags.Lookup("grep-color")); err != nil {
		output.Fatal("bind `grep-color` flag: %s", err)
	}

	flags.StringSlice("level-keys", []string{"level", "severity"}, "Keys for level in JSON")

	if err := viper.BindPFlag("level-keys", flags.Lookup("level-keys")); err != nil {
		output.Fatal("bind `level-keys` flag: %s", err)
	}

	flags.StringSlice("status-code-keys", []string{"status", "statusCode", "response_code", "http_status", "OriginStatus"}, "Keys for HTTP Status code in JSON")

	if err := viper.BindPFlag("status-code-keys", flags.Lookup("status-code-keys")); err != nil {
		output.Fatal("bind `status-code-keys` flag: %s", err)
	}
}
