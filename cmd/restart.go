package cmd

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"time"

	"github.com/ViBiOh/kmux/pkg/client"
	"github.com/ViBiOh/kmux/pkg/output"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
)

var restartCmd = &cobra.Command{
	Use:               "restart TYPE NAME",
	Short:             "Restart the given resource",
	ValidArgsFunction: resourceCompletion(restartKinds...),
	Args:              cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkSingleNamespace(cmd); err != nil {
			return err
		}

		kind := args[0]
		name := args[1]

		ctx, cancel := commandContext(cmd)
		defer cancel()

		var patch restartPatch

		patch.Spec.Template.Metadata.Annotations = map[string]string{
			"kmux.vibioh.fr/restartedAt": time.Now().Format(time.RFC3339),
		}

		if user := viper.GetString("user"); len(user) != 0 {
			patch.Spec.Template.Metadata.Annotations["kmux.vibioh.fr/restartedBy"] = user
		}

		payload, err := json.Marshal(patch)
		if err != nil {
			return fmt.Errorf("marshal patch: %w", err)
		}

		return clients.Execute(ctx, func(ctx context.Context, kube client.Kube) error {
			switch kind {
			case "ds", "daemonset", "daemonsets":
				if _, err := kube.AppsV1().DaemonSets(kube.Namespace).Patch(ctx, name, types.MergePatchType, payload, metav1.PatchOptions{}); err != nil {
					return fmt.Errorf("patch daemonset: %w", err)
				}

				return nil

			case "deploy", "deployment", "deployments":
				if _, err := kube.AppsV1().Deployments(kube.Namespace).Patch(ctx, name, types.MergePatchType, payload, metav1.PatchOptions{}); err != nil {
					return fmt.Errorf("patch deployment: %w", err)
				}

				return nil

			case "sts", "statefulset", "statefulsets":
				if _, err := kube.AppsV1().StatefulSets(kube.Namespace).Patch(ctx, name, types.MergePatchType, payload, metav1.PatchOptions{}); err != nil {
					return fmt.Errorf("patch statefulset: %w", err)
				}

				return nil

			case "job", "jobs":
				return replaceJob(ctx, kube, name)

			default:
				return fmt.Errorf("unhandled resource type `%s` for restart", kind)
			}
		})
	},
}

type restartPatch struct {
	Spec struct {
		Template struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		} `json:"template"`
	} `json:"spec"`
}

func replaceJob(ctx context.Context, kube client.Kube, name string) error {
	job, err := kube.BatchV1().Jobs(kube.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get job: %w", err)
	}

	job.Spec.Selector = nil
	delete(job.Spec.Template.Labels, "controller-uid")
	delete(job.Spec.Template.Labels, "batch.kubernetes.io/controller-uid")
	delete(job.Spec.Template.Labels, "job-name")
	delete(job.Spec.Template.Labels, "batch.kubernetes.io/job-name")

	job.ObjectMeta = metav1.ObjectMeta{
		Name:        job.Name,
		Namespace:   job.Namespace,
		Labels:      job.Labels,
		Annotations: job.Annotations,
	}

	job.Status = batchv1.JobStatus{}

	propagation := metav1.DeletePropagationBackground

	if err = kube.BatchV1().Jobs(kube.Namespace).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &propagation}); err != nil {
		return fmt.Errorf("delete job: %w", err)
	}

	if err = waitForJobDeletion(ctx, kube, name); err != nil {
		return fmt.Errorf("wait for deletion of job `%s`, it has been deleted: %w", name, err)
	}

	if _, err = kube.BatchV1().Jobs(kube.Namespace).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("recreate job `%s`, it has been deleted: %w", name, err)
	}

	return nil
}

func waitForJobDeletion(ctx context.Context, kube client.Kube, name string) error {
	return wait.PollUntilContextTimeout(ctx, 2*time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		_, err := kube.BatchV1().Jobs(kube.Namespace).Get(ctx, name, metav1.GetOptions{})

		switch {
		case apierrors.IsNotFound(err):
			return true, nil
		case apierrors.IsForbidden(err), apierrors.IsUnauthorized(err):
			return false, fmt.Errorf("get job: %w", err)
		default:
			return false, nil
		}
	})
}

func initRestart() {
	flags := restartCmd.Flags()

	flags.StringP("user", "u", "", "User added in the restartedBy annotation")

	if err := viper.BindPFlag("user", flags.Lookup("user")); err != nil {
		output.Fatal("bind `user` flag: %s", err)
	}
}
