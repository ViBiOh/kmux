package cmd

import (
	"strings"

	"github.com/ViBiOh/kmux/pkg/output"
	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"k8s.io/klog/v2"
)

type klogSink struct {
	funcr.Formatter
}

func (ks *klogSink) Info(level int, msg string, keysAndValues ...any) {
	prefix, args := ks.FormatInfo(level, msg, keysAndValues)

	output.Warn("", "%s", strings.TrimSpace(prefix+" "+args))
}

func (ks *klogSink) Error(err error, msg string, keysAndValues ...any) {
	prefix, args := ks.FormatError(err, msg, keysAndValues)

	output.Err("", "%s", strings.TrimSpace(prefix+" "+args))
}

func (ks *klogSink) WithValues(keysAndValues ...any) logr.LogSink { //nolint:ireturn // signature of logr.LogSink
	clone := *ks
	clone.AddValues(keysAndValues)

	return &clone
}

func (ks *klogSink) WithName(name string) logr.LogSink { //nolint:ireturn // signature of logr.LogSink
	clone := *ks
	clone.AddName(name)

	return &clone
}

// klog writes messages coming from the cluster straight to stderr, bypassing the sanitizing printer.
func routeKlog() {
	klog.SetLogger(logr.New(&klogSink{Formatter: funcr.NewFormatter(funcr.Options{})}))
}
