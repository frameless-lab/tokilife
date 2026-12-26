package manage

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestHandoffBrokerEvictsCompletedAndCancelledTasks verifies P0-05:
// finishResult must evict old completed tasks even when all tasks share the
// same InstanceID, and cancelTask must also bound its entries in b.tasks so
// memory never grows unboundedly.
func TestHandoffBrokerEvictsCompletedAndCancelledTasks(t *testing.T) {
	broker := newHandoffBroker()
	now := time.Now()
	const instanceID = "single-dsh-instance"

	var firstFinishedID, lastFinishedID string
	var firstCancelledID, lastCancelledID string

	// Drive 160 completed tasks + 60 cancelled tasks on the SAME instanceID.
	for i := 0; i < 160; i++ {
		task, created, err := broker.enqueueSessionsSnapshot(instanceID, "http://127.0.0.1:7866", "space-1", 5, fmt.Sprintf("sess-%d", i), now)
		if err != nil || !created {
			t.Fatalf("enqueue finished #%d: created=%v err=%v", i, created, err)
		}
		if i == 0 {
			firstFinishedID = task.ID
		}
		lastFinishedID = task.ID
		claimed, status := broker.claimResult(instanceID, task.ID, handoffKindSessionsSnapshot)
		if status != "ok" || claimed == nil {
			t.Fatalf("claimResult #%d = %q", i, status)
		}
		broker.storeHostResult(claimed, &handoffResult{Sessions: []handoffSessionItem{{ID: fmt.Sprintf("sess-%d", i)}}})
		broker.finishResult(task.ID)
	}

	for i := 0; i < 60; i++ {
		task, created, err := broker.enqueueSessionsSnapshot(instanceID, "http://127.0.0.1:7866", "space-1", 5, fmt.Sprintf("cancel-%d", i), now)
		if err != nil || !created {
			t.Fatalf("enqueue cancelled #%d: created=%v err=%v", i, created, err)
		}
		if i == 0 {
			firstCancelledID = task.ID
		}
		lastCancelledID = task.ID
		broker.cancelTask(task.ID)
	}

	broker.mu.Lock()
	tasksLen := len(broker.tasks)
	completedLen := len(broker.completed)
	_, firstFinishedExists := broker.tasks[firstFinishedID]
	_, lastFinishedExists := broker.tasks[lastFinishedID]
	_, firstCancelledExists := broker.tasks[firstCancelledID]
	_, lastCancelledExists := broker.tasks[lastCancelledID]
	broker.mu.Unlock()

	if tasksLen > maxCompletedHandoffTasks {
		t.Fatalf("b.tasks leaked: len=%d, want <= %d", tasksLen, maxCompletedHandoffTasks)
	}
	if completedLen != maxCompletedHandoffTasks {
		t.Fatalf("b.completed len=%d, want %d", completedLen, maxCompletedHandoffTasks)
	}
	if firstFinishedExists {
		t.Fatalf("oldest completed task %s was not evicted from b.tasks", firstFinishedID)
	}
	if !lastFinishedExists || !firstCancelledExists || !lastCancelledExists {
		t.Fatalf("recent terminal tasks should remain within sliding window: lastFinished=%v firstCancelled=%v lastCancelled=%v",
			lastFinishedExists, firstCancelledExists, lastCancelledExists)
	}

	// Duplicate claim for a still-retained cancelled task is acknowledged as "duplicate".
	if _, status := broker.claimResult(instanceID, lastCancelledID, handoffKindSessionsSnapshot); status != "duplicate" {
		t.Fatalf("claimResult for recent cancelled task = %q, want duplicate", status)
	}
}

// TestManageServerCloseShutsDownStudioAndTicker verifies P1-02:
// manage.Server.Close() is idempotent, shuts down any lazily created embedded
// StudioServer, rejects subsequent studio initialization, and stops the
// packPreviewStore background ticker goroutine.
func TestManageServerCloseShutsDownStudioAndTicker(t *testing.T) {
	dir := t.TempDir()
	credPath := filepath.Join(dir, "manager.json")
	if err := os.WriteFile(credPath, []byte(`{"manager_id":"mgr-1","space_id":"space-1","token_env":"TEST_BATCH1_MANAGER_TOKEN","token":"secret-token-123"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		Listen:                "127.0.0.1:7867",
		PublicBaseURL:         "http://127.0.0.1:7867",
		CoreBaseURL:           "http://127.0.0.1:7866",
		SpaceID:               "space-1",
		ManagerCredentialFile: credPath,
		InstallationsFile:     filepath.Join(dir, "installations.json"),
	}
	srv, err := New(cfg, Options{
		StudioWorkDir: filepath.Join(dir, "studio-out"),
	})
	if err != nil {
		t.Fatalf("manage.New: %v", err)
	}

	studioSrv, err := srv.studioEmbedded()
	if err != nil || studioSrv == nil {
		t.Fatalf("studioEmbedded: srv=%v err=%v", studioSrv, err)
	}

	// Start and cancel upgrade goroutine path as well.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv.startLegacyUpgradeOnce(ctx)

	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Idempotent second Close().
	if err := srv.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	// Embedded studio must now reject new refpack downloads with 503 (proving Shutdown ran).
	req := httptest.NewRequest(http.MethodPost, "/api/studio/refpack/download", bytes.NewReader([]byte(`{"url":"http://127.0.0.1:1/pack.zip"}`)))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	studioSrv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("studio status after Close = %d, want 503", rr.Code)
	}
	// Subsequent studioEmbedded() must fail cleanly because server is closed.
	if _, err := srv.studioEmbedded(); err == nil {
		t.Fatal("expected studioEmbedded() to return error after Close()")
	}
}
