package manage

import (
	"context"
	"testing"
	"time"
)

func TestHandoffBrokerSessionsSnapshotAndBindingMutate(t *testing.T) {
	broker := newHandoffBroker()
	now := time.Now()

	// Default limit (0 -> 5), capped limit (99 -> 20).
	t1, created, err := broker.enqueueSessionsSnapshot("inst-1", "http://127.0.0.1:7866", "local-space", 0, "sess-cur", now)
	if err != nil || !created {
		t.Fatalf("enqueueSessionsSnapshot default failed: created=%v err=%v", created, err)
	}
	if t1.Limit != handoffDefaultSessionsLimit {
		t.Fatalf("expected default limit %d, got %d", handoffDefaultSessionsLimit, t1.Limit)
	}

	// Coalesce identical pending snapshot request.
	t1Dup, createdDup, err := broker.enqueueSessionsSnapshot("inst-1", "http://127.0.0.1:7866", "local-space", 5, "sess-cur", now)
	if err != nil || createdDup || t1Dup.ID != t1.ID {
		t.Fatalf("expected coalesced task %s, got id=%s created=%v err=%v", t1.ID, t1Dup.ID, createdDup, err)
	}

	// Cap oversized limit at 20.
	t2, created, err := broker.enqueueSessionsSnapshot("inst-1", "http://127.0.0.1:7866", "local-space", 99, "sess-cur", now)
	if err != nil || !created || t2.Limit != handoffMaxSessionsLimit {
		t.Fatalf("expected capped limit %d, got limit=%d err=%v", handoffMaxSessionsLimit, t2.Limit, err)
	}

	// Enqueue session_binding_mutate task and verify view carries optimistic concurrency fields.
	t3, created, err := broker.enqueueSessionBindingMutate("inst-1", "http://127.0.0.1:7866", "local-space", sessionBindingMutateRequest{
		Action:          "rebind",
		SessionID:       "sess-1",
		AlbumID:         "alb-2",
		BindingID:       "bind-1",
		BindingRevision: 3,
		FromAlbumID:     "alb-1",
	}, now)
	if err != nil || !created {
		t.Fatalf("enqueueSessionBindingMutate failed: created=%v err=%v", created, err)
	}
	view := taskViewOf(t3)
	if view.Kind != handoffKindSessionBindingMutate || view.Action != "rebind" || view.BindingID != "bind-1" || view.BindingRevision != 3 || view.FromAlbumID != "alb-1" {
		t.Fatalf("unexpected task view: %+v", view)
	}

	// Poll returns first queued task (sessions_snapshot).
	polled := broker.poll(context.Background(), "inst-1", 50*time.Millisecond)
	if polled == nil || polled.TaskID != t1.ID || polled.Limit != 5 || polled.CurrentSessionID != "sess-cur" {
		t.Fatalf("unexpected polled task: %+v", polled)
	}
}
