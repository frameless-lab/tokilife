package manage

import (
	"context"
	"sync"
	"time"
)

const (
	handoffKindHostCheck            = "host_check"
	handoffKindProofCreate          = "proof_create"
	handoffKindSessionsSnapshot     = "sessions_snapshot"
	handoffKindSessionBindingMutate = "session_binding_mutate"

	handoffDefaultSessionsLimit = 5
	handoffMaxSessionsLimit     = 20
	handoffTaskMaxQueue         = 8
)

// handoffTask is one management-service request delivered to a DSH instance
// over the authenticated local poll channel. It carries no long-lived
// credential and no R05 proof; the proof only travels back in the result body.
type handoffTask struct {
	ID               string
	InstanceID       string
	Kind             string
	OpID             string
	CoreBaseURL      string
	SpaceID          string
	TargetSpaceID    string
	AlbumID          string
	IdempotencyKey   string
	Limit            int
	CurrentSessionID string
	Action           string
	SessionID        string
	BindingID        string
	BindingRevision  int64
	FromAlbumID      string
	CreatedAt        time.Time
	processing       bool
	completed        bool
	cancelled        bool
	result           *handoffResult
	resultCh         chan struct{}
	resultClosed     bool
}

type handoffTaskView struct {
	TaskID           string `json:"task_id"`
	InstanceID       string `json:"instance_id"`
	Kind             string `json:"kind"`
	CoreBaseURL      string `json:"core_base_url"`
	SpaceID          string `json:"space_id"`
	TargetSpaceID    string `json:"target_space_id,omitempty"`
	AlbumID          string `json:"album_id,omitempty"`
	IdempotencyKey   string `json:"idempotency_key,omitempty"`
	Limit            int    `json:"limit,omitempty"`
	CurrentSessionID string `json:"current_session_id,omitempty"`
	Action           string `json:"action,omitempty"`
	SessionID        string `json:"session_id,omitempty"`
	BindingID        string `json:"binding_id,omitempty"`
	BindingRevision  int64  `json:"binding_revision,omitempty"`
	FromAlbumID      string `json:"from_album_id,omitempty"`
}

func taskViewOf(task *handoffTask) *handoffTaskView {
	if task == nil {
		return nil
	}
	return &handoffTaskView{
		TaskID:           task.ID,
		InstanceID:       task.InstanceID,
		Kind:             task.Kind,
		CoreBaseURL:      task.CoreBaseURL,
		SpaceID:          task.SpaceID,
		TargetSpaceID:    task.TargetSpaceID,
		AlbumID:          task.AlbumID,
		IdempotencyKey:   task.IdempotencyKey,
		Limit:            task.Limit,
		CurrentSessionID: task.CurrentSessionID,
		Action:           task.Action,
		SessionID:        task.SessionID,
		BindingID:        task.BindingID,
		BindingRevision:  task.BindingRevision,
		FromAlbumID:      task.FromAlbumID,
	}
}

// handoffBindingAlbum / handoffBinding / handoffResult are the sanitized
// server-side result payloads returned by the DSH plugin. Proof is present
// only for a successful R05 link proof exchange.
type handoffBindingAlbum struct {
	AlbumID     string   `json:"album_id"`
	CharacterID string   `json:"character_id,omitempty"`
	DisplayName string   `json:"display_name,omitempty"`
	Scopes      []string `json:"scopes"`
	IsDefault   bool     `json:"is_default,omitempty"`
}

type handoffBinding struct {
	BindingID string                `json:"binding_id"`
	HostLabel string                `json:"host_label,omitempty"`
	Status    string                `json:"status,omitempty"`
	Revision  int64                 `json:"revision"`
	Albums    []handoffBindingAlbum `json:"albums,omitempty"`
}

type handoffSessionItem struct {
	ID        string `json:"id"`
	ShortID   string `json:"short_id,omitempty"`
	Title     string `json:"title,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
	Preview   string `json:"preview,omitempty"`
	Online    bool   `json:"online,omitempty"`
	Running   bool   `json:"running,omitempty"`
	IsCurrent bool   `json:"is_current,omitempty"`
}

type handoffSessionBindingItem struct {
	BindingID      string `json:"binding_id"`
	SessionID      string `json:"session_id"`
	AlbumID        string `json:"album_id"`
	CharacterID    string `json:"character_id,omitempty"`
	CharacterName  string `json:"character_name,omitempty"`
	AlbumName      string `json:"album_name,omitempty"`
	SessionTitle   string `json:"session_title,omitempty"`
	WorkspaceLabel string `json:"workspace_label,omitempty"`
	Revision       int64  `json:"revision"`
	Status         string `json:"status,omitempty"`
	MountError     string `json:"mount_error,omitempty"`
	Online         bool   `json:"online,omitempty"`
	BoundAt        int64  `json:"bound_at,omitempty"`
	UpdatedAt      int64  `json:"updated_at,omitempty"`
}

type sessionBindingMutateRequest struct {
	Action          string
	SessionID       string
	AlbumID         string
	BindingID       string
	BindingRevision int64
	FromAlbumID     string
}

type handoffResult struct {
	TaskID              string                      `json:"task_id"`
	Kind                string                      `json:"kind"`
	OK                  bool                        `json:"ok"`
	State               string                      `json:"state,omitempty"`
	Binding             *handoffBinding             `json:"binding,omitempty"`
	Proof               string                      `json:"proof,omitempty"`
	BindingID           string                      `json:"binding_id,omitempty"`
	ExpiresAt           string                      `json:"expires_at,omitempty"`
	Status              int                         `json:"status,omitempty"`
	Code                string                      `json:"code,omitempty"`
	CurrentSessionKnown bool                        `json:"current_session_known,omitempty"`
	Limit               int                         `json:"limit,omitempty"`
	Total               int                         `json:"total,omitempty"`
	HasMore             bool                        `json:"has_more,omitempty"`
	Sessions            []handoffSessionItem        `json:"sessions,omitempty"`
	Bindings            []handoffSessionBindingItem `json:"bindings,omitempty"`
	SessionBinding      *handoffSessionBindingItem  `json:"session_binding,omitempty"`
}

func newHandoffTaskID() (string, error) {
	raw, err := randomToken(16)
	if err != nil {
		return "", err
	}
	return "ho_" + raw, nil
}

type handoffBroker struct {
	mu        sync.Mutex
	queues    map[string][]*handoffTask
	tasks     map[string]*handoffTask
	waiters   map[string]chan struct{}
	completed []string
	seq       int64
}

func newHandoffBroker() *handoffBroker {
	return &handoffBroker{
		queues:  make(map[string][]*handoffTask),
		tasks:   make(map[string]*handoffTask),
		waiters: make(map[string]chan struct{}),
	}
}

func (b *handoffBroker) waitChannelLocked(instanceID string) chan struct{} {
	ch, ok := b.waiters[instanceID]
	if !ok {
		ch = make(chan struct{})
		b.waiters[instanceID] = ch
	}
	return ch
}

func (b *handoffBroker) broadcastLocked(instanceID string) {
	if ch, ok := b.waiters[instanceID]; ok {
		close(ch)
		delete(b.waiters, instanceID)
	}
}

func (b *handoffBroker) removeFromQueueLocked(instanceID, taskID string) {
	q := b.queues[instanceID]
	if len(q) == 0 {
		return
	}
	out := q[:0]
	for _, item := range q {
		if item.ID != taskID {
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		delete(b.queues, instanceID)
	} else {
		b.queues[instanceID] = out
	}
}

// enqueueHostCheck returns an already queued host_check task for the instance
// when one exists, otherwise appends a new one. Host checks never displace a
// pending proof task.
func (b *handoffBroker) enqueueHostCheck(instanceID, coreBaseURL, spaceID string, now time.Time) (*handoffTask, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, item := range b.queues[instanceID] {
		if item.Kind == handoffKindHostCheck && !item.completed && !item.cancelled {
			return item, false, nil
		}
	}
	if len(b.queues[instanceID]) >= handoffTaskMaxQueue {
		return nil, false, errHandoffQueueFull
	}
	id, err := newHandoffTaskID()
	if err != nil {
		return nil, false, err
	}
	task := &handoffTask{
		ID:          id,
		InstanceID:  instanceID,
		Kind:        handoffKindHostCheck,
		CoreBaseURL: coreBaseURL,
		SpaceID:     spaceID,
		CreatedAt:   now,
		resultCh:    make(chan struct{}),
	}
	b.tasks[id] = task
	b.queues[instanceID] = append(b.queues[instanceID], task)
	b.broadcastLocked(instanceID)
	return task, true, nil
}

func (b *handoffBroker) enqueueProofCreate(instanceID, coreBaseURL, spaceID, albumID, opID, key string, now time.Time) (*handoffTask, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, item := range b.queues[instanceID] {
		if item.Kind == handoffKindProofCreate && item.OpID == opID && !item.completed && !item.cancelled {
			return item, false, nil
		}
	}
	if len(b.queues[instanceID]) >= handoffTaskMaxQueue {
		return nil, false, errHandoffQueueFull
	}
	id, err := newHandoffTaskID()
	if err != nil {
		return nil, false, err
	}
	task := &handoffTask{
		ID:             id,
		InstanceID:     instanceID,
		Kind:           handoffKindProofCreate,
		OpID:           opID,
		CoreBaseURL:    coreBaseURL,
		SpaceID:        spaceID,
		TargetSpaceID:  spaceID,
		AlbumID:        albumID,
		IdempotencyKey: key,
		CreatedAt:      now,
		resultCh:       make(chan struct{}),
	}
	b.tasks[id] = task
	b.queues[instanceID] = append(b.queues[instanceID], task)
	b.broadcastLocked(instanceID)
	return task, true, nil
}

func normalizeSessionsLimit(limit int) int {
	if limit <= 0 {
		return handoffDefaultSessionsLimit
	}
	if limit > handoffMaxSessionsLimit {
		return handoffMaxSessionsLimit
	}
	return limit
}

// enqueueSessionsSnapshot queues an on-demand bounded snapshot request for the
// DSH host (default 5, capped at 20). Duplicate pending requests with the same
// limit and current session hint are coalesced.
func (b *handoffBroker) enqueueSessionsSnapshot(instanceID, coreBaseURL, spaceID string, limit int, currentSessionID string, now time.Time) (*handoffTask, bool, error) {
	normLimit := normalizeSessionsLimit(limit)
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, item := range b.queues[instanceID] {
		if item.Kind == handoffKindSessionsSnapshot && item.Limit == normLimit && item.CurrentSessionID == currentSessionID && !item.completed && !item.cancelled {
			return item, false, nil
		}
	}
	if len(b.queues[instanceID]) >= handoffTaskMaxQueue {
		return nil, false, errHandoffQueueFull
	}
	id, err := newHandoffTaskID()
	if err != nil {
		return nil, false, err
	}
	task := &handoffTask{
		ID:               id,
		InstanceID:       instanceID,
		Kind:             handoffKindSessionsSnapshot,
		CoreBaseURL:      coreBaseURL,
		SpaceID:          spaceID,
		Limit:            normLimit,
		CurrentSessionID: currentSessionID,
		CreatedAt:        now,
		resultCh:         make(chan struct{}),
	}
	b.tasks[id] = task
	b.queues[instanceID] = append(b.queues[instanceID], task)
	b.broadcastLocked(instanceID)
	return task, true, nil
}

// enqueueSessionBindingMutate queues a bind, rebind, or unbind operation to be
// executed by the DSH host against its local SessionBindingStore with optimistic
// binding_id/revision checks.
func (b *handoffBroker) enqueueSessionBindingMutate(instanceID, coreBaseURL, spaceID string, req sessionBindingMutateRequest, now time.Time) (*handoffTask, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.queues[instanceID]) >= handoffTaskMaxQueue {
		return nil, false, errHandoffQueueFull
	}
	id, err := newHandoffTaskID()
	if err != nil {
		return nil, false, err
	}
	task := &handoffTask{
		ID:              id,
		InstanceID:      instanceID,
		Kind:            handoffKindSessionBindingMutate,
		CoreBaseURL:     coreBaseURL,
		SpaceID:         spaceID,
		Action:          req.Action,
		SessionID:       req.SessionID,
		AlbumID:         req.AlbumID,
		BindingID:       req.BindingID,
		BindingRevision: req.BindingRevision,
		FromAlbumID:     req.FromAlbumID,
		CreatedAt:       now,
		resultCh:        make(chan struct{}),
	}
	b.tasks[id] = task
	b.queues[instanceID] = append(b.queues[instanceID], task)
	b.broadcastLocked(instanceID)
	return task, true, nil
}

func (b *handoffBroker) pendingForOp(instanceID, opID, kind string) *handoffTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, item := range b.queues[instanceID] {
		if item.Kind == kind && item.OpID == opID && !item.completed && !item.cancelled {
			return item
		}
	}
	return nil
}

func (b *handoffBroker) poll(ctx context.Context, instanceID string, wait time.Duration) *handoffTaskView {
	deadline := time.Now().Add(wait)
	for {
		b.mu.Lock()
		if q := b.queues[instanceID]; len(q) > 0 {
			task := q[0]
			if !task.completed && !task.cancelled && !task.processing {
				view := taskViewOf(task)
				b.mu.Unlock()
				return view
			}
		}
		ch := b.waitChannelLocked(instanceID)
		b.mu.Unlock()
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
			return nil
		case <-ctx.Done():
			timer.Stop()
			return nil
		}
	}
}

// cancelTask removes a queued task and marks it resolved so a late result is
// acknowledged without side effects.
func (b *handoffBroker) cancelTask(taskID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	task := b.tasks[taskID]
	if task == nil || task.completed {
		return
	}
	b.removeFromQueueLocked(task.InstanceID, task.ID)
	task.cancelled = true
	task.completed = true
	task.result = nil
	if !task.resultClosed {
		close(task.resultCh)
		task.resultClosed = true
	}
	b.recordCompletedLocked(taskID)
	b.broadcastLocked(task.InstanceID)
}

// claimResult associates an authenticated result with its task. Status is one
// of "ok", "duplicate", "in_progress", "unknown_task", "task_mismatch".
func (b *handoffBroker) claimResult(instanceID, taskID, kind string) (*handoffTask, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	task := b.tasks[taskID]
	if task == nil {
		return nil, "unknown_task"
	}
	if task.InstanceID != instanceID || task.Kind != kind {
		return nil, "task_mismatch"
	}
	if task.completed {
		return task, "duplicate"
	}
	if task.processing {
		return task, "in_progress"
	}
	b.removeFromQueueLocked(task.InstanceID, task.ID)
	task.processing = true
	return task, "ok"
}

// storeHostResult stores the parsed host_check result and wakes poll waiters.
func (b *handoffBroker) storeHostResult(task *handoffTask, result *handoffResult) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if task.result == nil {
		task.result = result
	}
	if !task.resultClosed {
		close(task.resultCh)
		task.resultClosed = true
	}
	b.broadcastLocked(task.InstanceID)
}

// finishResult marks a claimed result processed so duplicates are accepted
// without side effects.
func (b *handoffBroker) finishResult(taskID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	task := b.tasks[taskID]
	if task == nil {
		return
	}
	alreadyCompleted := task.completed
	task.processing = false
	task.completed = true
	if !task.resultClosed {
		close(task.resultCh)
		task.resultClosed = true
	}
	if !alreadyCompleted {
		b.recordCompletedLocked(taskID)
	}
	b.broadcastLocked(task.InstanceID)
}

const maxCompletedHandoffTasks = 128

func (b *handoffBroker) recordCompletedLocked(taskID string) {
	b.completed = append(b.completed, taskID)
	for len(b.completed) > maxCompletedHandoffTasks {
		drop := b.completed[0]
		b.completed = b.completed[1:]
		if old := b.tasks[drop]; old != nil && old.completed {
			delete(b.tasks, drop)
		}
	}
}

// releaseResult returns a claimed task to the queue when processing failed
// before any durable side effect, allowing the plugin to redeliver its result.
func (b *handoffBroker) releaseResult(taskID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	task := b.tasks[taskID]
	if task == nil || !task.processing {
		return
	}
	task.processing = false
	b.queues[task.InstanceID] = append([]*handoffTask{task}, b.queues[task.InstanceID]...)
	b.broadcastLocked(task.InstanceID)
}

func (b *handoffBroker) taskResult(task *handoffTask) *handoffResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	return task.result
}

func (b *handoffBroker) waitTaskResult(ctx context.Context, task *handoffTask, timeout time.Duration) *handoffResult {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-task.resultCh:
		return b.taskResult(task)
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return nil
	}
}
