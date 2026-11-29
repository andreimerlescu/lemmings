package events

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBus_SubscribeEmitUnsubscribe(t *testing.T) {
	bus := NewBus()
	defer bus.Close()

	var count atomic.Int64
	unsub := bus.Subscribe(func(e Event) {
		if e.Kind == LemmingBorn && e.LemmingNumber == 7 {
			count.Add(1)
		}
	})

	bus.Emit(Event{Kind: LemmingBorn, LemmingNumber: 7})
	if count.Load() != 1 {
		t.Fatalf("expected 1 event, got %d", count.Load())
	}

	unsub()
	bus.Emit(Event{Kind: LemmingBorn, LemmingNumber: 7})
	if count.Load() != 1 {
		t.Fatalf("unsubscribed handler should not fire, got %d", count.Load())
	}
}

func TestBus_FilterAndTee(t *testing.T) {
	bus := NewBus()
	defer bus.Close()

	var born, died atomic.Int64
	bus.Subscribe(Tee(
		Filter(func(Event) { born.Add(1) }, LemmingBorn),
		Filter(func(Event) { died.Add(1) }, LemmingDied),
	))

	bus.Emit(Event{Kind: LemmingBorn})
	bus.Emit(Event{Kind: VisitComplete})
	bus.Emit(Event{Kind: LemmingDied})

	if born.Load() != 1 || died.Load() != 1 {
		t.Errorf("born=%d died=%d, want 1 and 1", born.Load(), died.Load())
	}
}

func TestBus_ConcurrentEmitAndSubscribe(t *testing.T) {
	bus := NewBus()
	defer bus.Close()

	var received atomic.Int64
	bus.Subscribe(func(Event) { received.Add(1) })

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				bus.Emit(Event{Kind: VisitComplete})
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				unsub := bus.Subscribe(func(Event) {})
				unsub()
			}
		}()
	}
	wg.Wait()

	if received.Load() != 1600 {
		t.Errorf("expected 1600 events received, got %d", received.Load())
	}
}

func TestLog_RingBufferAndPayloadStrip(t *testing.T) {
	l := NewLog(3)
	for i := int64(1); i <= 5; i++ {
		l.Record(Event{Kind: ArtifactCaptured, LemmingNumber: i, Payload: "heavy-payload"})
	}
	snap := l.Snapshot()
	if len(snap) != 3 {
		t.Fatalf("expected ring capacity 3, got %d", len(snap))
	}
	for idx, want := range []int64{3, 4, 5} {
		if snap[idx].LemmingNumber != want {
			t.Errorf("snap[%d].LemmingNumber = %d, want %d", idx, snap[idx].LemmingNumber, want)
		}
		if snap[idx].Payload != nil {
			t.Errorf("snap[%d].Payload should be stripped to avoid retaining heavy objects", idx)
		}
	}
}

func TestBus_SubscriberMayUnsubscribeItself(t *testing.T) {
	bus := NewBus()
	defer bus.Close()

	var calls atomic.Int64
	var unsub func()
	unsub = bus.Subscribe(func(Event) {
		calls.Add(1)
		unsub()
	})

	bus.Emit(Event{Kind: LemmingBorn})
	bus.Emit(Event{Kind: LemmingBorn})
	if calls.Load() != 1 {
		t.Errorf("self-unsubscribing handler called %d times, want 1", calls.Load())
	}
}

func TestBus_ConcertAssetQueueAndScoutEvents(t *testing.T) {
	if AssetComplete != "asset.complete" {
		t.Errorf("AssetComplete = %q, want asset.complete", AssetComplete)
	}
	if AssetError != "asset.error" {
		t.Errorf("AssetError = %q, want asset.error", AssetError)
	}
	if QueuePoll != "waiting_room.poll" {
		t.Errorf("QueuePoll = %q, want waiting_room.poll", QueuePoll)
	}
	if ScoutVisit != "scout.visit" {
		t.Errorf("ScoutVisit = %q, want scout.visit", ScoutVisit)
	}

	bus := NewBus()
	defer bus.Close()
	log := NewLog(16)
	bus.Subscribe(log.AsSubscriber())

	var assetCount, pollCount, scoutCount atomic.Int64
	bus.Subscribe(Filter(func(e Event) {
		assetCount.Add(1)
	}, AssetComplete, AssetError))
	bus.Subscribe(Filter(func(e Event) {
		pollCount.Add(1)
	}, QueuePoll))
	bus.Subscribe(Filter(func(e Event) {
		scoutCount.Add(1)
	}, ScoutVisit))

	bus.Emit(Event{
		Kind:       AssetComplete,
		URL:        "https://example.com/assets/arcade.css",
		StatusCode: 200,
		AssetClass: "style",
		AdmitPass:  true,
		Payload:    "ephemeral",
	})
	bus.Emit(Event{
		Kind:       AssetError,
		URL:        "https://example.com/assets/logo.svg",
		StatusCode: 403,
		AssetClass: "image",
		Failed:     true,
		Banned:     true,
	})
	bus.Emit(Event{
		Kind:       QueuePoll,
		URL:        "https://example.com/queue/status",
		StatusCode: 200,
		Position:   4,
		QueuePolls: 3,
	})
	bus.Emit(Event{
		Kind:       ScoutVisit,
		URL:        "https://example.com/games",
		StatusCode: 200,
	})

	if assetCount.Load() != 2 || pollCount.Load() != 1 || scoutCount.Load() != 1 {
		t.Fatalf("filtered counts asset=%d poll=%d scout=%d, want 2, 1, 1",
			assetCount.Load(), pollCount.Load(), scoutCount.Load())
	}

	snap := log.Snapshot()
	if len(snap) != 4 {
		t.Fatalf("expected 4 logged events, got %d", len(snap))
	}
	if snap[0].AssetClass != "style" || !snap[0].AdmitPass || snap[0].Payload != nil {
		t.Errorf("snap[0] mismatch: %+v", snap[0])
	}
	if snap[1].AssetClass != "image" || !snap[1].Banned {
		t.Errorf("snap[1] mismatch: %+v", snap[1])
	}
	if snap[2].QueuePolls != 3 || snap[2].Position != 4 {
		t.Errorf("snap[2] mismatch: %+v", snap[2])
	}
	if snap[3].Kind != ScoutVisit || snap[3].StatusCode != 200 {
		t.Errorf("snap[3] mismatch: %+v", snap[3])
	}

	raw, err := json.Marshal(snap[0])
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var decoded Event
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if decoded.Kind != AssetComplete || decoded.AssetClass != "style" || !decoded.AdmitPass {
		t.Errorf("JSON round-trip mismatch: %+v", decoded)
	}
}

func TestEvent_PlanAndCohortScalarFieldsJSON(t *testing.T) {
	ev := Event{
		Kind:       VisitComplete,
		Method:     "POST",
		URL:        "https://example.com/api/checkout",
		StatusCode: 201,
		PlanName:   "buyer",
		StepIndex:  3,
		Role:       "plan",
		PlanPassed: true,
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("json.Unmarshal map: %v", err)
	}
	for k, want := range map[string]any{
		"method":      "POST",
		"plan_name":   "buyer",
		"step_index":  float64(3),
		"role":        "plan",
		"plan_passed": true,
	} {
		if m[k] != want {
			t.Errorf("JSON key %q = %#v, want %#v", k, m[k], want)
		}
	}
	var decoded Event
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal Event: %v", err)
	}
	if decoded.Method != "POST" || decoded.PlanName != "buyer" || decoded.StepIndex != 3 || decoded.Role != "plan" || !decoded.PlanPassed {
		t.Errorf("decoded mismatch: %+v", decoded)
	}
}

func TestEvent_CapacityAndProtocolFieldsAndLogPayloadClear(t *testing.T) {
	if CapacityLevel != "capacity.level" {
		t.Errorf("CapacityLevel = %q, want %q", CapacityLevel, "capacity.level")
	}
	if CapacityDone != "capacity.done" {
		t.Errorf("CapacityDone = %q, want %q", CapacityDone, "capacity.done")
	}

	bus := NewBus()
	defer bus.Close()
	log := NewLog(8)
	bus.Subscribe(log.AsSubscriber())

	var capacityCount atomic.Int64
	bus.Subscribe(Filter(func(Event) {
		capacityCount.Add(1)
	}, CapacityLevel, CapacityDone))

	levelEv := Event{
		Kind:        CapacityLevel,
		Protocol:    "mcp",
		Operation:   "tools/call",
		Backend:     "arcade-node-1",
		FramesSent:  12,
		FramesRecv:  14,
		SSEEvents:   7,
		Concurrency: 32,
		RPS:         412.5,
		P95:         48 * time.Millisecond,
		FailureRate: 0.0125,
		LevelPassed: true,
		LevelPhase:  "ramp",
		Payload:     &struct{ Heavy []byte }{Heavy: make([]byte, 1024)},
	}
	doneEv := Event{
		Kind:        CapacityDone,
		Protocol:    "ws",
		Operation:   "arcade.ping",
		Backend:     "arcade-node-2",
		Concurrency: 64,
		RPS:         780.0,
		P95:         95 * time.Millisecond,
		FailureRate: 0.005,
		LevelPassed: true,
		LevelPhase:  "soak",
		Payload:     "must-be-cleared",
	}

	bus.Emit(levelEv)
	bus.Emit(doneEv)

	if got := capacityCount.Load(); got != 2 {
		t.Fatalf("filtered capacity event count = %d, want 2", got)
	}

	snap := log.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("len(log.Snapshot()) = %d, want 2", len(snap))
	}
	for i, got := range snap {
		if got.Payload != nil {
			t.Errorf("snap[%d].Payload = %#v, want nil (cleared by Log.Record)", i, got.Payload)
		}
	}

	raw, err := json.Marshal(snap[0])
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("json.Unmarshal map: %v", err)
	}
	wantJSON := map[string]any{
		"kind":         "capacity.level",
		"protocol":     "mcp",
		"operation":    "tools/call",
		"backend":      "arcade-node-1",
		"frames_sent":  float64(12),
		"frames_recv":  float64(14),
		"sse_events":   float64(7),
		"concurrency":  float64(32),
		"rps":          412.5,
		"p95_ns":       float64(48 * time.Millisecond),
		"failure_rate": 0.0125,
		"level_passed": true,
		"level_phase":  "ramp",
	}
	for k, want := range wantJSON {
		if m[k] != want {
			t.Errorf("JSON key %q = %#v, want %#v", k, m[k], want)
		}
	}

	var decoded Event
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal Event: %v", err)
	}
	if decoded.Kind != CapacityLevel ||
		decoded.Protocol != "mcp" ||
		decoded.Operation != "tools/call" ||
		decoded.Backend != "arcade-node-1" ||
		decoded.FramesSent != 12 ||
		decoded.FramesRecv != 14 ||
		decoded.SSEEvents != 7 ||
		decoded.Concurrency != 32 ||
		decoded.RPS != 412.5 ||
		decoded.P95 != 48*time.Millisecond ||
		decoded.FailureRate != 0.0125 ||
		!decoded.LevelPassed ||
		decoded.LevelPhase != "ramp" {
		t.Errorf("round-trip Event mismatch: %+v", decoded)
	}

	// Zero-valued new scalar fields must be omitted in JSON output.
	emptyRaw, err := json.Marshal(Event{Kind: VisitComplete})
	if err != nil {
		t.Fatalf("json.Marshal zero event: %v", err)
	}
	var emptyMap map[string]any
	if err := json.Unmarshal(emptyRaw, &emptyMap); err != nil {
		t.Fatalf("json.Unmarshal zero event: %v", err)
	}
	for _, k := range []string{
		"protocol", "operation", "backend", "tls_version", "tls_cipher",
		"frames_sent", "frames_recv", "sse_events",
		"queue_delay_ns", "corrected_latency_ns", "rate_dropped",
		"concurrency", "per_terrain", "terrains", "rps", "p95_ns",
		"failure_rate", "level_passed", "level_phase",
	} {
		if _, exists := emptyMap[k]; exists {
			t.Errorf("zero-valued JSON key %q should be omitted, got %#v", k, emptyMap[k])
		}
	}
}

func TestEvent_TLSOpenLoopAndMultiTerrainFieldsJSON(t *testing.T) {
	log := NewLog(4)
	ev := Event{
		Kind:             VisitComplete,
		TLSVersion:       "TLS 1.3",
		TLSCipher:        "TLS_AES_128_GCM_SHA256",
		QueueDelay:       12 * time.Millisecond,
		CorrectedLatency: 45 * time.Millisecond,
		RateDropped:      9,
		PerTerrain:       8,
		Terrains:         4,
		Payload:          "must-be-cleared",
	}
	log.Record(ev)

	snap := log.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("len(snap) = %d, want 1", len(snap))
	}
	if snap[0].Payload != nil {
		t.Fatalf("Payload = %#v, want nil", snap[0].Payload)
	}

	raw, err := json.Marshal(snap[0])
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("json.Unmarshal map: %v", err)
	}
	wantJSON := map[string]any{
		"tls_version":          "TLS 1.3",
		"tls_cipher":           "TLS_AES_128_GCM_SHA256",
		"queue_delay_ns":       float64(12 * time.Millisecond),
		"corrected_latency_ns": float64(45 * time.Millisecond),
		"rate_dropped":         float64(9),
		"per_terrain":          float64(8),
		"terrains":             float64(4),
	}
	for k, want := range wantJSON {
		if m[k] != want {
			t.Errorf("JSON key %q = %#v, want %#v", k, m[k], want)
		}
	}

	var decoded Event
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal Event: %v", err)
	}
	if decoded.TLSVersion != "TLS 1.3" ||
		decoded.TLSCipher != "TLS_AES_128_GCM_SHA256" ||
		decoded.QueueDelay != 12*time.Millisecond ||
		decoded.CorrectedLatency != 45*time.Millisecond ||
		decoded.RateDropped != 9 ||
		decoded.PerTerrain != 8 ||
		decoded.Terrains != 4 {
		t.Errorf("round-trip Event mismatch: %+v", decoded)
	}
}

func BenchmarkBus_Emit_Concurrent(b *testing.B) {
	bus := NewBus()
	defer bus.Close()
	bus.Subscribe(func(Event) {})
	evt := Event{Kind: VisitComplete, StatusCode: 200}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			bus.Emit(evt)
		}
	})
}
