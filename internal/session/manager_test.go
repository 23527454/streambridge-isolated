package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/streambridge/streambridge/internal/config"
	"github.com/streambridge/streambridge/internal/input"
	"github.com/streambridge/streambridge/internal/media"
)

type fakeSource struct {
	mu       sync.Mutex
	url      string
	startErr error
	delay    time.Duration
	stopped  atomic.Int32
}

func (f *fakeSource) Start(ctx context.Context, url string) (<-chan *media.Frame, error) {
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.mu.Lock()
	f.url = url
	f.mu.Unlock()
	return make(chan *media.Frame, 8), nil
}

func (f *fakeSource) Tracks() (video, audio *media.Track) {
	return &media.Track{
			Type:   media.TrackVideo,
			Codec:  media.CodecH264,
			Width:  1280,
			Height: 720,
			FPS:    25,
		}, &media.Track{
			Type:       media.TrackAudio,
			Codec:      media.CodecAAC,
			SampleRate: 44100,
			Channels:   2,
		}
}

func (f *fakeSource) Stop() error {
	f.stopped.Add(1)
	return nil
}

func (f *fakeSource) Type() string { return "rtsp" }

func (f *fakeSource) SourceURL() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.url
}

func (f *fakeSource) stopCount() int32 { return f.stopped.Load() }

type fakeSourceFactory struct {
	mu         sync.Mutex
	sources    []*fakeSource
	failURL    string
	startDelay time.Duration
}

func (f *fakeSourceFactory) newSource(url string) input.Source {
	f.mu.Lock()
	defer f.mu.Unlock()
	src := &fakeSource{delay: f.startDelay}
	if url == f.failURL {
		src.startErr = fmt.Errorf("simulated input failure")
	}
	f.sources = append(f.sources, src)
	return src
}

func (f *fakeSourceFactory) snapshot() []*fakeSource {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*fakeSource, len(f.sources))
	copy(out, f.sources)
	return out
}

func newTestManager(maxStreams, maxIsolated int) (*Manager, *fakeSourceFactory) {
	cfg := config.Default()
	cfg.Performance.MaxStreams = maxStreams
	cfg.Performance.MaxIsolatedStreams = maxIsolated
	mgr := NewManager(cfg)
	factory := &fakeSourceFactory{}
	mgr.SetSourceFactory(factory.newSource)
	return mgr, factory
}

func TestPlayIsolatedDistinctClientsAndSharedDoesNotSeeThem(t *testing.T) {
	mgr, factory := newTestManager(20, 0)
	const source = "rtsp://camera.local/live/main"

	first, isNew, err := mgr.PlayIsolated(source, "client-a")
	if err != nil || !isNew {
		t.Fatalf("first PlayIsolated: session=%v isNew=%v err=%v", first, isNew, err)
	}
	second, isNew, err := mgr.PlayIsolated(source, "client-b")
	if err != nil || !isNew {
		t.Fatalf("second PlayIsolated: session=%v isNew=%v err=%v", second, isNew, err)
	}
	if first.ID == second.ID {
		t.Fatalf("different clientIds must get different streamIds, both=%s", first.ID)
	}
	if !strings.HasPrefix(first.ID, "iso_") || !strings.HasPrefix(second.ID, "iso_") {
		t.Fatalf("isolated streamId must use iso_ namespace: %s / %s", first.ID, second.ID)
	}
	if first.Source == second.Source {
		t.Fatalf("different clientIds must not share a Source instance")
	}
	if first.ClientID() != "client-a" || second.ClientID() != "client-b" ||
		!first.Isolated() || !second.Isolated() {
		t.Fatalf("isolated metadata is incorrect: %+v / %+v", first, second)
	}
	if len(factory.snapshot()) != 2 {
		t.Fatalf("expected two independent inputs, got %d", len(factory.snapshot()))
	}
	if len(mgr.sessions) != 0 || len(mgr.isolatedSessions) != 2 || len(mgr.isolatedByKey) != 2 {
		t.Fatalf("unexpected maps: shared=%d isolated=%d keys=%d",
			len(mgr.sessions), len(mgr.isolatedSessions), len(mgr.isolatedByKey))
	}
	if mgr.TotalStreams() != 2 {
		t.Fatalf("TotalStreams=%d, want 2", mgr.TotalStreams())
	}
	if got := len(mgr.List()); got != 2 {
		t.Fatalf("List length=%d, want 2", got)
	}
	if _, ok := mgr.GetByURL(source); ok {
		t.Fatalf("legacy shared-only GetByURL must not return an isolated session")
	}
	for _, sess := range []*Session{first, second} {
		if got, ok := mgr.Get(sess.ID); !ok || got != sess {
			t.Fatalf("Get(%s) failed for isolated stream", sess.ID)
		}
	}

	again, isNew, err := mgr.PlayIsolated(source, "client-a")
	if err != nil || isNew || again.ID != first.ID {
		t.Fatalf("idempotent PlayIsolated: id=%s isNew=%v err=%v", again.ID, isNew, err)
	}
	if len(factory.snapshot()) != 2 {
		t.Fatalf("idempotent call created another input")
	}

	if err := mgr.StopIsolated(first.ID); err != nil {
		t.Fatalf("StopIsolated(first): %v", err)
	}
	if err := mgr.StopIsolated(second.ID); err != nil {
		t.Fatalf("StopIsolated(second): %v", err)
	}
}

func TestSharedPlayUnchangedAndStopBoundaries(t *testing.T) {
	mgr, factory := newTestManager(20, 0)
	const source = "rtsp://camera.local/shared"

	shared, isNew, err := mgr.Play(source)
	if err != nil || !isNew {
		t.Fatalf("first shared Play: session=%v isNew=%v err=%v", shared, isNew, err)
	}
	sharedAgain, isNew, err := mgr.Play(source)
	if err != nil || isNew || sharedAgain != shared {
		t.Fatalf("shared reuse changed: same=%v isNew=%v err=%v", sharedAgain == shared, isNew, err)
	}
	if !strings.HasPrefix(shared.ID, "stream_") || shared.Isolated() || shared.ClientID() != "" {
		t.Fatalf("shared session metadata changed: id=%s isolated=%v clientId=%q",
			shared.ID, shared.Isolated(), shared.ClientID())
	}
	if len(factory.snapshot()) != 1 {
		t.Fatalf("shared Play created %d inputs for the same URL", len(factory.snapshot()))
	}

	isolated, isNew, err := mgr.PlayIsolated(source, "isolated-client")
	if err != nil || !isNew {
		t.Fatalf("PlayIsolated: session=%v isNew=%v err=%v", isolated, isNew, err)
	}
	if shared.ID == isolated.ID || len(factory.snapshot()) != 2 {
		t.Fatalf("shared and isolated must be independent sessions/sources")
	}

	var mismatch *StreamKindMismatchError
	if err := mgr.Stop(isolated.ID); !errors.As(err, &mismatch) || !mismatch.ActualIsolated {
		t.Fatalf("legacy Stop(isolatedID) error=%v, want StreamKindMismatchError(actual isolated)", err)
	}
	if _, ok := mgr.Get(isolated.ID); !ok {
		t.Fatalf("legacy Stop removed isolated stream")
	}
	if isolated.Source.(*fakeSource).stopCount() != 0 {
		t.Fatalf("legacy Stop stopped isolated input")
	}

	mismatch = nil
	if err := mgr.StopIsolated(shared.ID); !errors.As(err, &mismatch) || mismatch.ActualIsolated {
		t.Fatalf("StopIsolated(sharedID) error=%v, want StreamKindMismatchError(actual shared)", err)
	}
	if _, ok := mgr.Get(shared.ID); !ok {
		t.Fatalf("StopIsolated removed shared stream")
	}
	if shared.Source.(*fakeSource).stopCount() != 0 {
		t.Fatalf("StopIsolated stopped shared input")
	}

	if err := mgr.Stop(shared.ID); err != nil {
		t.Fatalf("legacy Stop(sharedID): %v", err)
	}
	if _, ok := mgr.Get(shared.ID); ok {
		t.Fatalf("legacy Stop did not remove shared stream")
	}
	if _, ok := mgr.Get(isolated.ID); !ok {
		t.Fatalf("legacy stopping shared stream affected isolated stream")
	}
	if shared.Source.(*fakeSource).stopCount() != 1 || isolated.Source.(*fakeSource).stopCount() != 0 {
		t.Fatalf("wrong Stop source calls: shared=%d isolated=%d",
			shared.Source.(*fakeSource).stopCount(), isolated.Source.(*fakeSource).stopCount())
	}

	if err := mgr.StopIsolated(isolated.ID); err != nil {
		t.Fatalf("StopIsolated(isolatedID): %v", err)
	}
	if _, ok := mgr.Get(isolated.ID); ok {
		t.Fatalf("StopIsolated did not remove isolated stream")
	}
	if isolated.Source.(*fakeSource).stopCount() != 1 {
		t.Fatalf("StopIsolated source stop count=%d, want 1", isolated.Source.(*fakeSource).stopCount())
	}
	select {
	case <-isolated.done:
	default:
		t.Fatalf("StopIsolated returned before dispatch cleanup completed")
	}
	if err := mgr.StopIsolated(isolated.ID); !errors.Is(err, ErrIsolatedStreamNotFound) {
		t.Fatalf("repeated StopIsolated error=%v, want not found", err)
	}
	if err := mgr.Stop("not-a-stream"); err == nil {
		t.Fatalf("legacy Stop on unknown ID should still return an error")
	} else {
		mismatch = nil
		if errors.As(err, &mismatch) {
			t.Fatalf("legacy Stop on unknown ID returned mismatch error: %v", err)
		}
	}
	if mgr.TotalStreams() != 0 || len(mgr.List()) != 0 {
		t.Fatalf("streams remain after stopping all: total=%d list=%d", mgr.TotalStreams(), len(mgr.List()))
	}
}

func TestPlayIsolatedIdempotentAndRestartAfterStop(t *testing.T) {
	mgr, factory := newTestManager(20, 0)
	const source = "rtsp://camera.local/restart"

	first, isNew, err := mgr.PlayIsolated(source, "same-client")
	if err != nil || !isNew {
		t.Fatalf("first PlayIsolated: %v %v", isNew, err)
	}
	again, isNew, err := mgr.PlayIsolated(source, "same-client")
	if err != nil || isNew || again.ID != first.ID {
		t.Fatalf("same source+clientId must reuse stream: id=%s new=%v err=%v", again.ID, isNew, err)
	}
	if len(factory.snapshot()) != 1 {
		t.Fatalf("idempotent call created duplicate Source")
	}
	if err := mgr.StopIsolated(first.ID); err != nil {
		t.Fatalf("StopIsolated: %v", err)
	}
	restarted, isNew, err := mgr.PlayIsolated(source, "same-client")
	if err != nil || !isNew {
		t.Fatalf("PlayIsolated after stop: new=%v err=%v", isNew, err)
	}
	if restarted.ID == first.ID {
		t.Fatalf("restart after stop reused old streamId %s", restarted.ID)
	}
	if len(factory.snapshot()) != 2 {
		t.Fatalf("restart after stop created %d sources, want 2", len(factory.snapshot()))
	}
	if err := mgr.StopIsolated(restarted.ID); err != nil {
		t.Fatalf("StopIsolated(restarted): %v", err)
	}
}

func TestPlayIsolatedConcurrentAndRepeatedStops(t *testing.T) {
	mgr, factory := newTestManager(100, 0)
	factory.startDelay = 2 * time.Millisecond
	const source = "rtsp://camera.local/concurrent"
	const sameKeyCallers = 24

	start := make(chan struct{})
	ids := make([]string, sameKeyCallers)
	errs := make([]error, sameKeyCallers)
	var wg sync.WaitGroup
	for i := 0; i < sameKeyCallers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			sess, _, err := mgr.PlayIsolated(source, "same-client")
			if err == nil {
				ids[i] = sess.ID
			}
			errs[i] = err
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent same-key call %d: %v", i, err)
		}
		if ids[i] != ids[0] {
			t.Fatalf("concurrent same-key returned different IDs: %s vs %s", ids[i], ids[0])
		}
	}
	if len(factory.snapshot()) != 1 || len(mgr.isolatedSessions) != 1 {
		t.Fatalf("concurrent same-key created duplicates: sources=%d sessions=%d",
			len(factory.snapshot()), len(mgr.isolatedSessions))
	}
	if err := mgr.StopIsolated(ids[0]); err != nil {
		t.Fatalf("stop same-key stream: %v", err)
	}

	const clientCount = 16
	start = make(chan struct{})
	created := make([]*Session, clientCount)
	errs = make([]error, clientCount)
	for i := 0; i < clientCount; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			sess, _, err := mgr.PlayIsolated(source, fmt.Sprintf("client-%02d", i))
			created[i] = sess
			errs[i] = err
		}(i)
	}
	close(start)
	wg.Wait()

	seen := make(map[string]struct{}, clientCount)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent distinct call %d: %v", i, err)
		}
		if created[i] == nil || !strings.HasPrefix(created[i].ID, "iso_") {
			t.Fatalf("invalid session for distinct call %d", i)
		}
		if _, exists := seen[created[i].ID]; exists {
			t.Fatalf("duplicate streamId %s for distinct clientIds", created[i].ID)
		}
		seen[created[i].ID] = struct{}{}
	}
	if len(factory.snapshot()) != clientCount+1 || len(mgr.isolatedSessions) != clientCount {
		t.Fatalf("unexpected creation counts: sources=%d sessions=%d",
			len(factory.snapshot()), len(mgr.isolatedSessions))
	}

	start = make(chan struct{})
	results := make(chan error, clientCount*2)
	for _, sess := range created {
		for dup := 0; dup < 2; dup++ {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				<-start
				results <- mgr.StopIsolated(id)
			}(sess.ID)
		}
	}
	close(start)
	wg.Wait()
	close(results)

	successes, notFounds := 0, 0
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrIsolatedStreamNotFound):
			notFounds++
		default:
			t.Fatalf("unexpected concurrent StopIsolated error: %v", err)
		}
	}
	if successes != clientCount || notFounds != clientCount {
		t.Fatalf("concurrent/repeated stop results: success=%d notFound=%d, want %d/%d",
			successes, notFounds, clientCount, clientCount)
	}
	if len(mgr.isolatedSessions) != 0 || len(mgr.isolatedByKey) != 0 || len(mgr.sessions) != 0 {
		t.Fatalf("map residue: isolated=%d keys=%d shared=%d",
			len(mgr.isolatedSessions), len(mgr.isolatedByKey), len(mgr.sessions))
	}
	if mgr.TotalStreams() != 0 {
		t.Fatalf("TotalStreams=%d after concurrent stops", mgr.TotalStreams())
	}
	mgr.limitMu.Lock()
	pending, pendingIso := mgr.pendingTotal, mgr.pendingIsolated
	active, activeIso := mgr.activeTotal, mgr.activeIsolated
	mgr.limitMu.Unlock()
	if pending != 0 || pendingIso != 0 || active != 0 || activeIso != 0 {
		t.Fatalf("quota counters leaked: pending=%d/%d active=%d/%d",
			pending, pendingIso, active, activeIso)
	}
	for i, src := range factory.snapshot() {
		if src.stopCount() != 1 {
			t.Fatalf("source %d Stop count=%d, want exactly 1", i, src.stopCount())
		}
	}
	for _, sess := range created {
		select {
		case <-sess.done:
		default:
			t.Fatalf("session %s done channel not closed after StopIsolated", sess.ID)
		}
	}
}

func TestStreamResourceLimitsAndFailedStartRelease(t *testing.T) {
	mgr, factory := newTestManager(3, 1)

	shared1, _, err := mgr.Play("rtsp://camera.local/one")
	if err != nil {
		t.Fatalf("shared1: %v", err)
	}
	isolated1, _, err := mgr.PlayIsolated("rtsp://camera.local/two", "limit-client-1")
	if err != nil {
		t.Fatalf("isolated1: %v", err)
	}

	if _, _, err := mgr.PlayIsolated("rtsp://camera.local/two", "limit-client-2"); err == nil ||
		!strings.Contains(err.Error(), "最大独立流数") {
		t.Fatalf("second isolated stream error=%v, want max_isolated_streams", err)
	}
	// At capacity, idempotent calls for an existing stream must still succeed.
	if again, isNew, err := mgr.PlayIsolated("rtsp://camera.local/two", "limit-client-1"); err != nil || isNew || again.ID != isolated1.ID {
		t.Fatalf("idempotent isolated call at capacity: %v %v %v", again, isNew, err)
	}
	if again, isNew, err := mgr.Play("rtsp://camera.local/one"); err != nil || isNew || again.ID != shared1.ID {
		t.Fatalf("idempotent shared call at capacity: %v %v %v", again, isNew, err)
	}
	if len(factory.snapshot()) != 2 {
		t.Fatalf("rejected call must not create a Source; sources=%d", len(factory.snapshot()))
	}

	shared2, _, err := mgr.Play("rtsp://camera.local/three")
	if err != nil {
		t.Fatalf("shared2 should fit remaining global slot: %v", err)
	}
	if _, _, err := mgr.Play("rtsp://camera.local/four"); err == nil ||
		!strings.Contains(err.Error(), "最大流数") {
		t.Fatalf("shared overflow error=%v, want max_streams", err)
	}

	if err := mgr.StopIsolated(isolated1.ID); err != nil {
		t.Fatalf("StopIsolated: %v", err)
	}
	isolated2, _, err := mgr.PlayIsolated("rtsp://camera.local/two", "limit-client-2")
	if err != nil {
		t.Fatalf("isolated slot not released after stop: %v", err)
	}
	if err := mgr.Stop(shared1.ID); err != nil {
		t.Fatalf("Stop shared1: %v", err)
	}
	if err := mgr.Stop(shared2.ID); err != nil {
		t.Fatalf("Stop shared2: %v", err)
	}
	if err := mgr.StopIsolated(isolated2.ID); err != nil {
		t.Fatalf("Stop isolated2: %v", err)
	}

	// A failed Start must release its pending reservation and not poison later calls.
	factory.failURL = "rtsp://camera.local/fail"
	if _, _, err := mgr.PlayIsolated(factory.failURL, "fail-client"); err == nil {
		t.Fatalf("expected simulated Start failure")
	}
	if _, _, err := mgr.Play(factory.failURL); err == nil {
		t.Fatalf("expected simulated shared Start failure")
	}
	mgr.limitMu.Lock()
	pending, pendingIso := mgr.pendingTotal, mgr.pendingIsolated
	active, activeIso := mgr.activeTotal, mgr.activeIsolated
	mgr.limitMu.Unlock()
	if pending != 0 || pendingIso != 0 || active != 0 || activeIso != 0 {
		t.Fatalf("failed Start leaked quota: pending=%d/%d active=%d/%d",
			pending, pendingIso, active, activeIso)
	}
	failover, _, err := mgr.PlayIsolated("rtsp://camera.local/recovered", "recovered-client")
	if err != nil {
		t.Fatalf("PlayIsolated after failed Start: %v", err)
	}
	if err := mgr.StopIsolated(failover.ID); err != nil {
		t.Fatalf("Stop recovered: %v", err)
	}
	if mgr.TotalStreams() != 0 {
		t.Fatalf("TotalStreams=%d, want 0", mgr.TotalStreams())
	}
}

func TestValidateClientID(t *testing.T) {
	valid := []string{"client-a", "a", strings.Repeat("x", 128), "设备-01", "a b"}
	for _, id := range valid {
		if err := ValidateClientID(id); err != nil {
			t.Fatalf("ValidateClientID(%q) unexpected error: %v", id, err)
		}
	}
	invalid := []string{"", "   ", strings.Repeat("x", 129), "bad\x00id", "bad\nid"}
	for _, id := range invalid {
		if err := ValidateClientID(id); err == nil {
			t.Fatalf("ValidateClientID(%q) should fail", id)
		}
	}
}
