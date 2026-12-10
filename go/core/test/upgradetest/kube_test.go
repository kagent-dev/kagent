package upgradetest

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestWorkersReady(t *testing.T) {
	const image = "ateworker:new"
	worker := func(status ...corev1.ContainerStatus) corev1.Pod {
		return corev1.Pod{
			Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Image: image}}},
			Status: corev1.PodStatus{ContainerStatuses: status},
		}
	}
	ready := corev1.ContainerStatus{Name: "worker", Image: image, Ready: true}
	deleting := worker(ready)
	deleting.DeletionTimestamp = &metav1.Time{}

	for _, scenario := range []struct {
		name string
		pods []corev1.Pod
		want bool
	}{
		{name: "Given every pod ready on the new image, when checking the workers, assert that they are ready", pods: []corev1.Pod{worker(ready), worker(ready)}, want: true},
		{name: "Given a ready pod and a Pending pod, when checking the workers, assert that they are not ready", pods: []corev1.Pod{worker(ready), worker()}},
		{name: "Given a pod on the old image, when checking the workers, assert that they are not ready", pods: []corev1.Pod{worker(ready), worker(corev1.ContainerStatus{Name: "worker", Image: "ateworker:old", Ready: true})}},
		{name: "Given a pod not yet ready on the new image, when checking the workers, assert that they are not ready", pods: []corev1.Pod{worker(corev1.ContainerStatus{Name: "worker", Image: image})}},
		{name: "Given a pod being deleted, when checking the workers, assert that they are not ready", pods: []corev1.Pod{worker(ready), deleting}},
		{name: "Given no pods, when checking the workers, assert that they are not ready"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			require.Equal(t, scenario.want, workersReady(scenario.pods, image))
		})
	}
}
