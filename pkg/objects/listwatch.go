package objects

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	log "github.com/sirupsen/logrus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
)

const (
	// listPageSize is the most objects one page of a list holds. A kind is processed page
	// by page, so at most listConcurrency pages sit in memory at once, whatever the size
	// of the cluster.
	listPageSize = 100
	// secretListPageSize is the page size for core Secrets, whose objects can each be up
	// to 1 MiB (Helm keeps a release of up to that size per revision).
	secretListPageSize = 10
	// listConcurrency is the most kinds listed at once.
	listConcurrency = 2
	// listRetryInitial and listRetryMax bound the wait before a failed list or watch is
	// tried again; the wait doubles after each failure in a row.
	listRetryInitial = time.Second
	listRetryMax     = 2 * time.Minute
	// shortestWatchTimeout is the shortest server-side timeout of one watch request. Each
	// request picks a timeout between it and twice it, so watches of all kinds do not
	// expire together.
	shortestWatchTimeout = 5 * time.Minute
	// shortWatch is how soon after it opened a watch that ends without an event counts as
	// failed, and is retried with backoff.
	shortWatch = 10 * time.Second
	// watchFailuresBeforeRelist is how many watch failures in a row, other than an expired
	// resource version, end the watch in a new list. A watch the API server keeps refusing,
	// say after RBAC was narrowed (403) or while an aggregated API server is down (503),
	// then still sends the kind's objects by lists, and a list that fails too puts the kind
	// in carrier.failedKinds.
	watchFailuresBeforeRelist = 5
)

// errRelist reports that a watch can no longer resume from its resource version.
var errRelist = errors.New("watch expired; relisting")

// runKind lists gvr page by page, then watches it from the list's resource version,
// until ctx is canceled. A watch that expires, or fails watchFailuresBeforeRelist times in a
// row, leads to a new list; a list or watch that fails is tried again with backoff. A failed list is reported with listFailed, so the
// kind appears in carrier.failedKinds until a list succeeds.
func (w *Watcher) runKind(ctx context.Context, gvr schema.GroupVersionResource, s *objectStore) {
	wait := listRetryInitial
	for ctx.Err() == nil {
		rv, err := w.listKind(ctx, gvr, s)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			w.listFailed(gvr, err)
			sleepCtx(ctx, jittered(wait))
			wait = min(backoffFactor*wait, listRetryMax)
			continue
		}
		gaveUp, healthy := w.watchKind(ctx, gvr, s, rv)
		if !gaveUp || healthy {
			wait = listRetryInitial
		}
		if !gaveUp {
			continue
		}
		// The watch kept failing. The backoff carries over to the next list, so a kind
		// whose watch is refused is listed again at most about every listRetryMax; it
		// starts over after a healthy watch, so incidents days apart do not compound.
		sleepCtx(ctx, jittered(wait))
		wait = min(backoffFactor*wait, listRetryMax)
	}
}

// listKind lists gvr in pages and hands each page to s, holding s.mu for the whole list so
// that a retry or resend of one of the kind's objects cannot interleave with it. It waits
// for one of listConcurrency slots first. It returns the resource version to watch from.
//
// The list is a quorum read (no resourceVersion), not one from the watch cache
// (resourceVersion "0"): a cached list can hold versions older than the ones sent before a
// restart, which would then be sent with newer timestamps, and before Kubernetes 1.31 the
// watch cache ignores Limit and returns the whole kind in one response, the memory the pages
// bound. From 1.31, consistent lists are served from the watch cache anyway.
func (w *Watcher) listKind(ctx context.Context, gvr schema.GroupVersionResource, s *objectStore) (string, error) {
	select {
	case w.listSlots <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-w.listSlots }()

	s.listing.Store(true)
	defer s.listing.Store(false)
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := int64(listPageSize)
	if gvr == secretsGVR {
		limit = secretListPageSize
	}
	l := s.beginList()
	opts := metav1.ListOptions{Limit: limit}
	for {
		list, err := w.dyn.Resource(gvr).List(ctx, opts)
		if err != nil {
			if apierrors.IsResourceExpired(err) && opts.Continue != "" {
				// The continue token expired mid-list; start the list over.
				l = s.beginList()
				opts.Continue = ""
				continue
			}
			return "", err
		}
		for i := range list.Items {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			s.listItem(l, &list.Items[i])
		}
		if list.GetContinue() == "" {
			s.finishList(l)
			return list.GetResourceVersion(), nil
		}
		opts.Continue = list.GetContinue()
	}
}

// watchKind watches gvr from rv and hands every event to s, until ctx is canceled or the
// watch can no longer resume, which ends in a new list. gaveUp reports that it ended after
// w.watchFailuresBeforeRelist failures in a row, and healthy that a watch delivered events
// or stayed open before them.
func (w *Watcher) watchKind(ctx context.Context, gvr schema.GroupVersionResource, s *objectStore, rv string) (gaveUp, healthy bool) {
	wait := listRetryInitial
	failures := 0
	// failed counts one failure and reports whether the watch gives up for a new list.
	failed := func() bool {
		failures++
		if failures >= w.watchFailuresBeforeRelist {
			w.warner.warn(log.WithField("gvr", GVRString(gvr)).WithField("failures", failures), "objects: watch keeps failing; listing the kind again")
			return true
		}
		sleepCtx(ctx, jittered(wait))
		wait = min(backoffFactor*wait, listRetryMax)
		return false
	}
	for ctx.Err() == nil {
		timeout := int64((shortestWatchTimeout + time.Duration(rand.Int64N(int64(shortestWatchTimeout)))) / time.Second) //nolint:gosec // jitter, not security
		wi, err := w.dyn.Resource(gvr).Watch(ctx, metav1.ListOptions{
			ResourceVersion:     rv,
			AllowWatchBookmarks: true,
			TimeoutSeconds:      &timeout,
		})
		if err != nil {
			if apierrors.IsResourceExpired(err) || apierrors.IsGone(err) || ctx.Err() != nil {
				return false, healthy
			}
			w.warner.warn(log.WithError(err).WithField("gvr", GVRString(gvr)), "objects: watch failed; retrying")
			if failed() {
				return true, healthy
			}
			continue
		}
		opened := time.Now()
		next, events, err := s.consume(ctx, wi, rv)
		wi.Stop()
		if errors.Is(err, errRelist) {
			return false, healthy
		}
		rv = next
		// A watch that ends with an error, or soon after it opened without delivering an
		// event, is retried with backoff, so one kind whose API server keeps closing its
		// watch cannot spend the client's shared rate limit.
		if ctx.Err() == nil && (err != nil || (events == 0 && time.Since(opened) < shortWatch)) {
			if err != nil {
				w.warner.warn(log.WithError(err).WithField("gvr", GVRString(gvr)), "objects: watch ended with an error; retrying")
			}
			if failed() {
				return true, healthy
			}
			continue
		}
		wait = listRetryInitial
		failures = 0
		healthy = true
	}
	return false, healthy
}

// consume hands the events of wi to s until wi ends, and returns the last resource version
// seen and the number of events. It returns errRelist when the watch reports that rv is
// too old.
func (s *objectStore) consume(ctx context.Context, wi watch.Interface, rv string) (string, int, error) {
	events := 0
	for {
		select {
		case <-ctx.Done():
			return rv, events, ctx.Err()
		case ev, ok := <-wi.ResultChan():
			if !ok {
				return rv, events, nil
			}
			if ev.Type == watch.Error {
				err := apierrors.FromObject(ev.Object)
				if apierrors.IsResourceExpired(err) || apierrors.IsGone(err) {
					return rv, events, errRelist
				}
				return rv, events, err
			}
			events++
			u, isObject := ev.Object.(*unstructured.Unstructured)
			if !isObject {
				continue
			}
			if v := u.GetResourceVersion(); v != "" {
				rv = v
			}
			switch ev.Type {
			case watch.Added:
				_ = s.Add(u)
			case watch.Modified:
				_ = s.Update(u)
			case watch.Deleted:
				_ = s.Delete(u)
			case watch.Bookmark, watch.Error:
			}
		}
	}
}

// getByName fetches one object by name with a List filtered on metadata.name. The chart
// grants the carrier list and watch on every resource but not get, because a wildcard get
// also matches subresources such as nodes/proxy and pods/exec. It returns a NotFound error
// when no object of that name exists. It is a quorum read, like a GET without a
// resourceVersion.
func getByName(ctx context.Context, res dynamic.ResourceInterface, gr schema.GroupResource, name string) (*unstructured.Unstructured, error) {
	list, err := res.List(ctx, metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("metadata.name", name).String()})
	if err != nil {
		return nil, err
	}
	for i := range list.Items {
		if list.Items[i].GetName() == name {
			return &list.Items[i], nil
		}
	}
	return nil, apierrors.NewNotFound(gr, name)
}

// jittered returns d scaled by a random factor between 0.5 and 1.
func jittered(d time.Duration) time.Duration {
	half := d / backoffFactor
	return half + time.Duration(rand.Int64N(int64(half)+1)) //nolint:gosec // jitter, not security
}

// sleepCtx waits for d or until ctx is canceled.
func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
