package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/streambridge/streambridge/internal/config"
	"github.com/streambridge/streambridge/internal/input"
	"github.com/streambridge/streambridge/internal/media"
	"github.com/streambridge/streambridge/internal/session"
)

type httpTestSource struct {
	url     string
	stopped atomic.Int32
}

func (s *httpTestSource) Start(ctx context.Context, sourceURL string) (<-chan *media.Frame, error) {
	s.url = sourceURL
	return make(chan *media.Frame, 8), nil
}

func (s *httpTestSource) Tracks() (video, audio *media.Track) {
	return &media.Track{
		Type:   media.TrackVideo,
		Codec:  media.CodecH264,
		Width:  640,
		Height: 360,
		FPS:    25,
	}, nil
}

func (s *httpTestSource) Stop() error {
	s.stopped.Add(1)
	return nil
}

func (s *httpTestSource) Type() string      { return "rtsp" }
func (s *httpTestSource) SourceURL() string { return s.url }
func (s *httpTestSource) stopCount() int32  { return s.stopped.Load() }
func (s *httpTestSource) isActive() bool    { return s.stopped.Load() == 0 }

type httpTestFactory struct {
	mu      sync.Mutex
	sources []*httpTestSource
}

func (f *httpTestFactory) newSource(string) input.Source {
	src := &httpTestSource{}
	f.mu.Lock()
	f.sources = append(f.sources, src)
	f.mu.Unlock()
	return src
}

func (f *httpTestFactory) snapshot() []*httpTestSource {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*httpTestSource, len(f.sources))
	copy(out, f.sources)
	return out
}

func (f *httpTestFactory) activeCount() int {
	active := 0
	for _, src := range f.snapshot() {
		if src.isActive() {
			active++
		}
	}
	return active
}

type isolatedAPITest struct {
	t       *testing.T
	server  *httptest.Server
	mgr     *session.Manager
	factory *httpTestFactory
	client  *http.Client
}

func newIsolatedAPITest(t *testing.T) *isolatedAPITest {
	t.Helper()
	cfg := config.Default()
	mgr := session.NewManager(cfg)
	factory := &httpTestFactory{}
	mgr.SetSourceFactory(factory.newSource)
	srv := New(cfg, mgr, log.New(io.Discard, "", 0), "test")
	ts := httptest.NewServer(srv.buildHandler())
	t.Cleanup(ts.Close)
	return &isolatedAPITest{
		t:       t,
		server:  ts,
		mgr:     mgr,
		factory: factory,
		client:  ts.Client(),
	}
}

func (a *isolatedAPITest) request(method, path string, query url.Values) (int, []byte) {
	a.t.Helper()
	raw := a.server.URL + path
	if query != nil {
		raw += "?" + query.Encode()
	}
	req, err := http.NewRequest(method, raw, nil)
	if err != nil {
		a.t.Fatalf("NewRequest(%s %s): %v", method, raw, err)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, raw, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		a.t.Fatalf("read %s %s: %v", method, raw, err)
	}
	return resp.StatusCode, body
}

func (a *isolatedAPITest) requestMap(method, path string, query url.Values) (int, map[string]interface{}) {
	a.t.Helper()
	code, body := a.request(method, path, query)
	var result map[string]interface{}
	if err := json.Unmarshal(body, &result); err != nil {
		a.t.Fatalf("decode %s %s response %q: %v", method, path, body, err)
	}
	return code, result
}

func (a *isolatedAPITest) streams() []map[string]interface{} {
	a.t.Helper()
	code, body := a.request(http.MethodGet, "/api/streams", nil)
	if code != http.StatusOK {
		a.t.Fatalf("GET /api/streams status=%d body=%s", code, body)
	}
	var result []map[string]interface{}
	if err := json.Unmarshal(body, &result); err != nil {
		a.t.Fatalf("decode streams %q: %v", body, err)
	}
	return result
}

func (a *isolatedAPITest) playIsolated(method, source, clientID string) (int, map[string]interface{}) {
	a.t.Helper()
	return a.requestMap(method, "/api/play-isolated", url.Values{
		"url":      {source},
		"format":   {"flv"},
		"clientId": {clientID},
	})
}

func (a *isolatedAPITest) stopIsolated(id string) (int, map[string]interface{}) {
	a.t.Helper()
	return a.requestMap(http.MethodPost, "/api/stop-isolated", url.Values{"id": {id}})
}

func (a *isolatedAPITest) playShared(source string) (int, map[string]interface{}) {
	a.t.Helper()
	return a.requestMap(http.MethodGet, "/api/play", url.Values{"url": {source}, "format": {"flv"}})
}

func (a *isolatedAPITest) stopShared(id string) (int, map[string]interface{}) {
	a.t.Helper()
	return a.requestMap(http.MethodPost, "/api/stop", url.Values{"id": {id}})
}

func assertLegacyStreamFields(t *testing.T, entry map[string]interface{}) {
	t.Helper()
	for _, key := range []string{
		"id", "source", "type", "viewers", "uptime", "frames", "bytesIn", "videoCodec", "audioCodec",
	} {
		if _, ok := entry[key]; !ok {
			t.Fatalf("/api/streams entry is missing legacy field %q: %#v", key, entry)
		}
	}
}

func TestHTTPIsolatedDistinctClientsAndStopOne(t *testing.T) {
	api := newIsolatedAPITest(t)
	const source = "rtsp://camera.local:554/live/main"

	codeA, a := api.playIsolated(http.MethodGet, source, "client-a")
	codeB, b := api.playIsolated(http.MethodGet, source, "client-b")
	if codeA != http.StatusOK || codeB != http.StatusOK {
		t.Fatalf("play-isolated status: A=%d B=%d bodies=%v / %v", codeA, codeB, a, b)
	}
	idA, _ := a["streamId"].(string)
	idB, _ := b["streamId"].(string)
	if idA == "" || idB == "" || idA == idB {
		t.Fatalf("different clientIds must return distinct non-empty streamIds: %q / %q", idA, idB)
	}
	if !strings.HasPrefix(idA, "iso_") || !strings.HasPrefix(idB, "iso_") {
		t.Fatalf("isolated streamIds must use iso_ prefix: %q / %q", idA, idB)
	}
	if a["isolated"] != true || b["isolated"] != true ||
		a["clientId"] != "client-a" || b["clientId"] != "client-b" {
		t.Fatalf("missing isolation markers: A=%v B=%v", a, b)
	}
	if a["source"] != source || a["format"] != "flv" {
		t.Fatalf("play-isolated response must stay compatible with play: %v", a)
	}
	if ws, _ := a["wsUrl"].(string); !strings.Contains(ws, "/ws/"+idA) {
		t.Fatalf("unexpected wsUrl %q for %s", ws, idA)
	}

	streams := api.streams()
	if len(streams) != 2 {
		t.Fatalf("/api/streams after two isolated starts has %d entries: %#v", len(streams), streams)
	}
	seen := map[string]map[string]interface{}{}
	for _, entry := range streams {
		assertLegacyStreamFields(t, entry)
		id, _ := entry["id"].(string)
		seen[id] = entry
		if entry["isolated"] != true || entry["source"] != source {
			t.Fatalf("unexpected isolated /api/streams entry: %#v", entry)
		}
	}
	if seen[idA] == nil || seen[idB] == nil {
		t.Fatalf("/api/streams missing returned IDs: %#v", streams)
	}
	if seen[idA]["clientId"] != "client-a" || seen[idB]["clientId"] != "client-b" {
		t.Fatalf("/api/streams clientId mismatch: %#v", streams)
	}
	if len(api.factory.snapshot()) != 2 {
		t.Fatalf("expected two independent input instances, got %d", len(api.factory.snapshot()))
	}

	code, stopped := api.stopIsolated(idA)
	if code != http.StatusOK || stopped["status"] != "stopped" ||
		stopped["id"] != idA || stopped["isolated"] != true {
		t.Fatalf("stop-isolated A: code=%d body=%v", code, stopped)
	}
	streams = api.streams()
	if len(streams) != 1 || streams[0]["id"] != idB || streams[0]["isolated"] != true {
		t.Fatalf("/api/streams after stopping A: %#v", streams)
	}
	sources := api.factory.snapshot()
	if len(sources) != 2 || sources[0].stopCount() != 1 || !sources[1].isActive() {
		t.Fatalf("stopping A affected wrong input: stopped=%d/%d",
			sources[0].stopCount(), sources[1].stopCount())
	}
	code, health := api.requestMap(http.MethodGet, "/api/health", nil)
	if code != http.StatusOK || health["streams"] != float64(1) {
		t.Fatalf("health after stop: code=%d body=%v", code, health)
	}
	if code, body := api.stopIsolated(idB); code != http.StatusOK || body["status"] != "stopped" {
		t.Fatalf("stop-isolated B: code=%d body=%v", code, body)
	}
	if streams = api.streams(); len(streams) != 0 {
		t.Fatalf("/api/streams not empty after stopping both: %#v", streams)
	}
	if api.factory.activeCount() != 0 {
		t.Fatalf("input instances still active: %d", api.factory.activeCount())
	}
}

func TestHTTPSharedReuseAndStopIsolationBoundaries(t *testing.T) {
	api := newIsolatedAPITest(t)
	const source = "rtsp://camera.local:554/live/shared"

	code1, s1 := api.playShared(source)
	code2, s2 := api.playShared(source)
	if code1 != http.StatusOK || code2 != http.StatusOK {
		t.Fatalf("legacy play statuses: %d/%d", code1, code2)
	}
	sharedID, _ := s1["streamId"].(string)
	if sharedID == "" || s2["streamId"] != sharedID {
		t.Fatalf("legacy /api/play no longer shares one stream: %v / %v", s1, s2)
	}
	if !strings.HasPrefix(sharedID, "stream_") {
		t.Fatalf("shared streamId namespace changed: %q", sharedID)
	}
	for _, key := range []string{"wsUrl", "streamId", "format", "source"} {
		if _, ok := s1[key]; !ok {
			t.Fatalf("legacy play response missing %q: %v", key, s1)
		}
	}
	if _, ok := s1["isolated"]; ok {
		t.Fatalf("legacy play response gained unsolicited field: %v", s1)
	}
	if len(api.factory.snapshot()) != 1 {
		t.Fatalf("legacy play created %d inputs, want 1", len(api.factory.snapshot()))
	}

	streams := api.streams()
	if len(streams) != 1 || streams[0]["id"] != sharedID || streams[0]["isolated"] != false {
		t.Fatalf("shared /api/streams entry: %#v", streams)
	}
	assertLegacyStreamFields(t, streams[0])
	if _, ok := streams[0]["clientId"]; ok {
		t.Fatalf("shared /api/streams entry should not gain clientId: %#v", streams[0])
	}

	code, iso := api.playIsolated(http.MethodGet, source, "iso-client")
	if code != http.StatusOK {
		t.Fatalf("play-isolated alongside shared: %d %v", code, iso)
	}
	isoID, _ := iso["streamId"].(string)
	if len(api.factory.snapshot()) != 2 {
		t.Fatalf("isolated and shared must use different inputs, got %d", len(api.factory.snapshot()))
	}

	code, body := api.stopShared(isoID)
	if code != http.StatusConflict || body["error"] != true ||
		!strings.Contains(body["reason"].(string), "独立流") {
		t.Fatalf("legacy stop must reject isolated ID with 409: code=%d body=%v", code, body)
	}
	if len(api.streams()) != 2 {
		t.Fatalf("legacy stop(isolatedID) removed/changed a stream")
	}

	code, body = api.stopIsolated(sharedID)
	if code != http.StatusConflict || body["error"] != true ||
		!strings.Contains(body["reason"].(string), "共享流") {
		t.Fatalf("stop-isolated must reject shared ID with 409: code=%d body=%v", code, body)
	}
	if len(api.streams()) != 2 {
		t.Fatalf("stop-isolated(sharedID) removed/changed a stream")
	}
	sources := api.factory.snapshot()
	if sources[0].stopCount() != 0 || sources[1].stopCount() != 0 {
		t.Fatalf("mismatched stop calls changed source state: %d/%d",
			sources[0].stopCount(), sources[1].stopCount())
	}

	code, body = api.stopShared(sharedID)
	if code != http.StatusOK || body["status"] != "stopped" || body["id"] != sharedID {
		t.Fatalf("legacy stop(sharedID): code=%d body=%v", code, body)
	}
	streams = api.streams()
	if len(streams) != 1 || streams[0]["id"] != isoID || streams[0]["isolated"] != true {
		t.Fatalf("legacy stop affected isolated stream: %#v", streams)
	}
	sources = api.factory.snapshot()
	if sources[0].stopCount() != 1 || sources[1].stopCount() != 0 {
		t.Fatalf("legacy stop source counts: %d/%d", sources[0].stopCount(), sources[1].stopCount())
	}
	if code, body = api.stopIsolated(isoID); code != http.StatusOK || body["isolated"] != true {
		t.Fatalf("stop-isolated final: code=%d body=%v", code, body)
	}
	if len(api.streams()) != 0 || api.factory.activeCount() != 0 {
		t.Fatalf("residual streams or inputs after final stop")
	}
	if code, body = api.stopIsolated(isoID); code != http.StatusNotFound || body["error"] != true {
		t.Fatalf("repeated stop-isolated should be 404/no-op: code=%d body=%v", code, body)
	}
	if code, body = api.stopShared(sharedID); code != http.StatusNotFound || body["error"] != true {
		t.Fatalf("repeated legacy stop should stay 404: code=%d body=%v", code, body)
	}
}

func TestHTTPPlayIsolatedIdempotentRestartAndValidation(t *testing.T) {
	api := newIsolatedAPITest(t)
	const source = "rtsp://camera.local:554/live/idempotent"

	code, first := api.playIsolated(http.MethodGet, source, "stable-client")
	if code != http.StatusOK {
		t.Fatalf("first play-isolated: %d %v", code, first)
	}
	firstID, _ := first["streamId"].(string)
	code, again := api.playIsolated(http.MethodPost, source, "stable-client")
	if code != http.StatusOK || again["streamId"] != firstID {
		t.Fatalf("idempotent POST alias: code=%d first=%q again=%v", code, firstID, again)
	}
	if len(api.factory.snapshot()) != 1 || len(api.streams()) != 1 {
		t.Fatalf("idempotent call duplicated input/record: sources=%d streams=%d",
			len(api.factory.snapshot()), len(api.streams()))
	}
	if code, body := api.stopIsolated(firstID); code != http.StatusOK {
		t.Fatalf("stop first: %d %v", code, body)
	}
	if code, body := api.stopIsolated(firstID); code != http.StatusNotFound {
		t.Fatalf("repeated stop status=%d body=%v, want 404", code, body)
	}

	code, restarted := api.playIsolated(http.MethodGet, source, "stable-client")
	if code != http.StatusOK {
		t.Fatalf("restart play-isolated: %d %v", code, restarted)
	}
	restartedID, _ := restarted["streamId"].(string)
	if restartedID == "" || restartedID == firstID || len(api.factory.snapshot()) != 2 {
		t.Fatalf("restart after stop should create a new stream/input: old=%q new=%q sources=%d",
			firstID, restartedID, len(api.factory.snapshot()))
	}
	if code, body := api.stopIsolated(restartedID); code != http.StatusOK {
		t.Fatalf("stop restarted: %d %v", code, body)
	}

	// Method / query validation.
	if code, _ := api.request(http.MethodGet, "/api/stop-isolated", url.Values{"id": {firstID}}); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/stop-isolated status=%d, want 405", code)
	}
	if code, _ := api.request(http.MethodPut, "/api/play-isolated", nil); code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT /api/play-isolated status=%d, want 405", code)
	}
	validationCases := []struct {
		name  string
		query url.Values
	}{
		{"missing url", url.Values{"clientId": {"c"}}},
		{"missing clientId", url.Values{"url": {source}}},
		{"blank clientId", url.Values{"url": {source}, "clientId": {"   "}}},
		{"too long clientId", url.Values{"url": {source}, "clientId": {strings.Repeat("x", 129)}}},
		{"control clientId", url.Values{"url": {source}, "clientId": {"bad\x01id"}}},
		{"invalid scheme", url.Values{"url": {"ftp://camera/live"}, "clientId": {"c"}}},
	}
	for _, tc := range validationCases {
		code, body := api.requestMap(http.MethodGet, "/api/play-isolated", tc.query)
		if code != http.StatusBadRequest || body["error"] != true {
			t.Fatalf("%s: status=%d body=%v, want 400 error JSON", tc.name, code, body)
		}
	}
	if code, body := api.requestMap(http.MethodPost, "/api/stop-isolated", nil); code != http.StatusBadRequest {
		t.Fatalf("missing stop id: status=%d body=%v", code, body)
	}
	if code, body := api.requestMap(http.MethodPost, "/api/stop-isolated", url.Values{"id": {"not-iso"}}); code != http.StatusNotFound {
		t.Fatalf("unknown stop-isolated id: status=%d body=%v, want 404", code, body)
	}
}

func TestHTTPConcurrentIsolatedCallsAndRepeatedStops(t *testing.T) {
	api := newIsolatedAPITest(t)
	const source = "rtsp://camera.local:554/live/concurrent"

	const sameKeyCalls = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	ids := make([]string, sameKeyCalls)
	statuses := make([]int, sameKeyCalls)
	for i := 0; i < sameKeyCalls; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			code, body := api.playIsolated(http.MethodGet, source, "same-client")
			statuses[i] = code
			ids[i], _ = body["streamId"].(string)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range ids {
		if statuses[i] != http.StatusOK || ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("concurrent same-key call %d: status=%d id=%q want id=%q", i, statuses[i], ids[i], ids[0])
		}
	}
	if len(api.factory.snapshot()) != 1 || len(api.streams()) != 1 {
		t.Fatalf("concurrent same-key duplicated: sources=%d streams=%d",
			len(api.factory.snapshot()), len(api.streams()))
	}
	if code, body := api.stopIsolated(ids[0]); code != http.StatusOK {
		t.Fatalf("stop same-key: %d %v", code, body)
	}

	const clientCount = 12
	createdIDs := make([]string, clientCount)
	createStatuses := make([]int, clientCount)
	start = make(chan struct{})
	for i := 0; i < clientCount; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			code, body := api.playIsolated(http.MethodGet, source, "client-"+string(rune('a'+i)))
			createStatuses[i] = code
			createdIDs[i], _ = body["streamId"].(string)
		}(i)
	}
	close(start)
	wg.Wait()
	unique := make(map[string]struct{}, clientCount)
	for i := range createdIDs {
		if createStatuses[i] != http.StatusOK || createdIDs[i] == "" {
			t.Fatalf("concurrent distinct call %d: status=%d id=%q", i, createStatuses[i], createdIDs[i])
		}
		if _, ok := unique[createdIDs[i]]; ok {
			t.Fatalf("duplicate ID %s for distinct clientIds", createdIDs[i])
		}
		unique[createdIDs[i]] = struct{}{}
	}
	if len(api.factory.snapshot()) != clientCount+1 || len(api.streams()) != clientCount {
		t.Fatalf("unexpected counts after concurrent creation: sources=%d streams=%d",
			len(api.factory.snapshot()), len(api.streams()))
	}

	start = make(chan struct{})
	stopCodes := make(chan int, clientCount*2)
	for _, id := range createdIDs {
		for dup := 0; dup < 2; dup++ {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				<-start
				code, _ := api.stopIsolated(id)
				stopCodes <- code
			}(id)
		}
	}
	close(start)
	wg.Wait()
	close(stopCodes)
	okCount, notFoundCount := 0, 0
	for code := range stopCodes {
		switch code {
		case http.StatusOK:
			okCount++
		case http.StatusNotFound:
			notFoundCount++
		default:
			t.Fatalf("concurrent stop unexpected status %d", code)
		}
	}
	if okCount != clientCount || notFoundCount != clientCount {
		t.Fatalf("concurrent/repeated stop statuses: 200=%d 404=%d, want %d/%d",
			okCount, notFoundCount, clientCount, clientCount)
	}
	if streams := api.streams(); len(streams) != 0 {
		t.Fatalf("/api/streams residue after concurrent stops: %#v", streams)
	}
	if api.mgr.TotalStreams() != 0 || api.factory.activeCount() != 0 {
		t.Fatalf("residue after concurrent stops: total=%d activeInputs=%d",
			api.mgr.TotalStreams(), api.factory.activeCount())
	}
	for i, src := range api.factory.snapshot() {
		if src.stopCount() != 1 {
			t.Fatalf("input %d Stop count=%d, want 1", i, src.stopCount())
		}
	}
	// The server stays usable after concurrent stop/repeat-stop traffic.
	code, final := api.playIsolated(http.MethodGet, source, "after-concurrency")
	if code != http.StatusOK || final["isolated"] != true {
		t.Fatalf("play-isolated after concurrency: code=%d body=%v", code, final)
	}
	if code, body := api.stopIsolated(final["streamId"].(string)); code != http.StatusOK {
		t.Fatalf("final stop: %d %v", code, body)
	}
}
