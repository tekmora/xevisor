package podmap

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// The watch must outlive the sync deadline. Start() previously took ONE context
// and handed it to factory.Start(), so the caller's `defer cancel()` on its
// bounded sync context stopped the watch immediately: the UID index froze at its
// startup contents and every pod created later degraded to a raw UID label.
func TestInformerKeepsWatchingAfterSyncContextIsCancelled(t *testing.T) {
	const node = "example-gpu-node-2"

	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ai", Name: "at-startup", UID: "uid-startup"},
		Spec:       corev1.PodSpec{NodeName: node},
	})

	inf, err := NewInformer(client, node)
	if err != nil {
		t.Fatalf("NewInformer: %v", err)
	}

	runCtx, stop := context.WithCancel(context.Background())
	defer stop()
	syncCtx, cancelSync := context.WithTimeout(runCtx, 10*time.Second)
	if err := inf.Start(runCtx, syncCtx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Exactly what the caller's `defer cancel()` does once startup finishes.
	cancelSync()

	// Handler dispatch lags WaitForCacheSync slightly, so poll.
	if !waitForUID(inf, "uid-startup") {
		t.Fatal("pod present at startup was not indexed")
	}

	// A pod created AFTER the sync context is cancelled must still be indexed.
	if _, err := client.CoreV1().Pods("ai").Create(runCtx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ai", Name: "after-sync", UID: "uid-after"},
		Spec:       corev1.PodSpec{NodeName: node},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create pod: %v", err)
	}

	if !waitForUID(inf, "uid-after") {
		t.Fatal("pod created after the sync context was cancelled never reached the index — the watch died with syncCtx")
	}
	if ns, name, _ := inf.Lookup("uid-after"); ns != "ai" || name != "after-sync" {
		t.Fatalf("Lookup = %q/%q, want ai/after-sync", ns, name)
	}
}

func waitForUID(inf *Informer, uid string) bool {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, ok := inf.Lookup(uid); ok {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}
