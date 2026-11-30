package descriptions

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"

	"github.com/newrelic/nri-kube-events/pkg/common"
)

// described is one HandleObject call: the object's name, verb and its "v" label.
type described struct {
	name, verb, version string
}

type recordingHandler struct {
	got []described
	mu  sync.Mutex
}

func (h *recordingHandler) HandleObject(o common.KubeObject) error {
	var m metav1.Object
	switch obj := o.Obj.(type) {
	case *v1.Pod:
		m = obj
	case *v1.Service:
		m = obj
	default:
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.got = append(h.got, described{name: m.GetName(), verb: o.Verb, version: m.GetLabels()["v"]})
	return nil
}

func (h *recordingHandler) has(want described) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, d := range h.got {
		if d == want {
			return true
		}
	}
	return false
}

func pod(name, version string) *v1.Pod {
	return &v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: map[string]string{"v": version}}}
}

// The router describes every add and update of every informer it is given. It takes no
// input from the object-state carrier, so describe output is the same with object state on
// or off.
func TestRouterDescribesEveryAddAndUpdate(t *testing.T) {
	client := fake.NewClientset(pod("p1", "1"), &v1.Service{ObjectMeta: metav1.ObjectMeta{Name: "s1", Namespace: "default"}})
	stop := make(chan struct{})
	factory := informers.NewSharedInformerFactory(client, 0)
	infs := []cache.SharedIndexInformer{
		factory.Core().V1().Pods().Informer(),
		factory.Core().V1().Services().Informer(),
	}
	h := &recordingHandler{}
	r := NewRouter(infs, map[string]ObjectHandler{"test": h})
	factory.Start(stop)
	factory.WaitForCacheSync(stop)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(stop)
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
		factory.Shutdown()
	})

	eventually := func(want described) {
		t.Helper()
		require.Eventually(t, func() bool { return h.has(want) }, 5*time.Second, 5*time.Millisecond, "%v described", want)
	}
	eventually(described{"p1", "ADDED", "1"})
	eventually(described{"s1", "ADDED", ""})

	_, err := client.CoreV1().Pods("default").Update(context.Background(), pod("p1", "2"), metav1.UpdateOptions{})
	require.NoError(t, err)
	eventually(described{"p1", "UPDATE", "2"})
}
