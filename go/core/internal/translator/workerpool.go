package translator

import (
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"istio.io/istio/pkg/kube/krt"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

// ResolveWorkerPool returns the WorkerPool that a Substrate policy in source
// references. Which pools a namespace may use is left to RBAC and admission.
func ResolveWorkerPool(ctx krt.HandlerContext, pools krt.Collection[*atev1.WorkerPool], source string, ref v1alpha3.WorkerPoolReference) (*atev1.WorkerPool, error) {
	key := ref.NamespacedName(source)
	pool := krt.FetchOne(ctx, pools, krt.FilterObjectName(key))
	if pool == nil {
		return nil, &WorkerPoolNotFoundError{WorkerPool: key}
	}
	return *pool, nil
}
