// Package podmap resolves a pod UID to its namespace/name. The informer variant
// watches only the pods scheduled to this node (fieldSelector spec.nodeName), so
// it needs read-only list/watch on pods and nothing else. Static and Noop cover
// tests and the card-totals-only fallback where no API access is granted.
package podmap

import (
	"context"
	"fmt"
	"sync"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

type nsName struct{ namespace, name string }

// Informer keeps a UID->identity index of the pods scheduled to one node.
type Informer struct {
	mu      sync.RWMutex
	byUID   map[string]nsName
	factory informers.SharedInformerFactory
}

// NewInformer builds a node-scoped pod informer. It does not start it.
func NewInformer(client kubernetes.Interface, node string) (*Informer, error) {
	factory := informers.NewSharedInformerFactoryWithOptions(client, 0,
		informers.WithTweakListOptions(func(o *metav1.ListOptions) {
			o.FieldSelector = fields.OneTermEqualSelector("spec.nodeName", node).String()
		}),
	)
	inf := &Informer{byUID: map[string]nsName{}, factory: factory}
	if _, err := factory.Core().V1().Pods().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { inf.set(obj) },
		UpdateFunc: func(_, obj any) { inf.set(obj) },
		DeleteFunc: func(obj any) { inf.del(obj) },
	}); err != nil {
		return nil, fmt.Errorf("add pod event handler: %w", err)
	}
	return inf, nil
}

// Start runs the informer under runCtx and blocks until its cache has synced or
// syncCtx is done. The two contexts MUST be separate: the watch lives for
// runCtx, while syncCtx only bounds the initial sync. Passing one
// context.WithTimeout for both cancels the watch as soon as the caller returns,
// which silently freezes the UID index at its startup contents — every pod
// created later then falls back to a raw UID label (observed 2026-08-02:
// llama-swap's 20 GB attributed to a bare UID with no namespace).
func (i *Informer) Start(runCtx, syncCtx context.Context) error {
	i.factory.Start(runCtx.Done())
	for typ, ok := range i.factory.WaitForCacheSync(syncCtx.Done()) {
		if !ok {
			return fmt.Errorf("pod informer cache for %v did not sync", typ)
		}
	}
	return nil
}

func (i *Informer) set(obj any) {
	p, ok := obj.(*corev1.Pod)
	if !ok {
		return
	}
	i.mu.Lock()
	i.byUID[string(p.UID)] = nsName{p.Namespace, p.Name}
	i.mu.Unlock()
}

func (i *Informer) del(obj any) {
	p, ok := obj.(*corev1.Pod)
	if !ok {
		tomb, tok := obj.(cache.DeletedFinalStateUnknown)
		if !tok {
			return
		}
		if p, ok = tomb.Obj.(*corev1.Pod); !ok {
			return
		}
	}
	i.mu.Lock()
	delete(i.byUID, string(p.UID))
	i.mu.Unlock()
}

// Lookup resolves a pod UID to its namespace and name.
func (i *Informer) Lookup(uid string) (string, string, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	n, ok := i.byUID[uid]
	return n.namespace, n.name, ok
}

// Static is a fixed UID->{namespace,name} map for tests.
type Static map[string][2]string

// Lookup resolves against the static map.
func (s Static) Lookup(uid string) (string, string, bool) {
	v, ok := s[uid]
	if !ok {
		return "", "", false
	}
	return v[0], v[1], true
}

// Noop resolves nothing; callers then label per-pod series with the raw UID.
type Noop struct{}

// Lookup always reports not-found.
func (Noop) Lookup(string) (string, string, bool) { return "", "", false }
