// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package main - Wotan integration layer
// Handles all Wotan client operations with defensive error handling

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	wotanClient "unheaded/pkg/wotan-client"
	// Using package-level log from main.go (Kingdom's native logger)
)

// Wotan topic constants
const (
	TopicTasksCreated = "tasks.created"
	TopicTasksUpdated = "tasks.updated"
	TopicTasksDeleted = "tasks.deleted"
	TopicTasks        = "tasks.*" // Wildcard subscription

	// Timeline topics - THE META MOMENT
	TopicTimelineUpdates = "timeline.updates"
)

// Common errors
var (
	ErrNilClient         = errors.New("wotan client cannot be nil")
	ErrNilContext        = errors.New("context cannot be nil")
	ErrEmptyTopic        = errors.New("topic cannot be empty")
	ErrInvalidTask       = errors.New("task validation failed")
	ErrMarshalFailed     = errors.New("failed to marshal task")
	ErrPublishFailed     = errors.New("failed to publish to wotan")
	ErrSubscribeFailed   = errors.New("failed to subscribe to wotan")
	ErrStreamFailed      = errors.New("failed to stream from wotan")
	ErrTaskNotFound      = errors.New("task not found")
	ErrEmptyTaskID       = errors.New("task ID cannot be empty")
	ErrTaskAlreadyExists = errors.New("task with ID already exists")
	ErrPersistFailed     = errors.New("task store write failed")
)

// WotanClient interface for testing
type WotanClient interface {
	Subscribe(ctx context.Context, topic, displayName string) (*wotanClient.Subscriber, error)
	Publish(ctx context.Context, topic string, payload []byte) error
	GetMessages(ctx context.Context, topic string, afterSeq int64, limit int) ([]*wotanClient.Message, error)
	StreamMessages(ctx context.Context, topic string) (<-chan *wotanClient.Message, error)
	Close() error
}

// wellQueueMax bounds the inbound cards held while the Well is down.
const wellQueueMax = 256

// inbound is one tasks.* message waiting for the Well.
type inbound struct {
	event string // task.created, task.updated, task.deleted
	task  Task
}

// WellQueued is the number of inbound cards waiting for the Well (/health
// well_queued).
func (tm *TaskManager) WellQueued() int {
	if tm == nil {
		return 0
	}
	tm.qmu.Lock()
	defer tm.qmu.Unlock()
	return len(tm.wellQ)
}

// TaskManager handles task operations with Wotan integration
type TaskManager struct {
	client WotanClient
	store  TaskStore // SQLite or Postgres persistence — the memory
	tasks  map[string]*Task
	mu     sync.RWMutex

	// Subscription state
	subscribed         bool
	timelineSubscribed bool
	subMu              sync.RWMutex

	// Wait/Drain — track inflight async publishes so shutdown doesn't lose data
	inflight sync.WaitGroup

	// Timeline manager for THE META MOMENT
	timelineManager *TimelineManager

	// SSE broadcast function
	broadcast func(eventType string, data interface{})

	// Lifetime of the two Wotan message streams. They used to run on the
	// context passed to Initialize — which main() built with a 10s timeout and
	// cancelled the moment Initialize returned, so both streams logged
	// "stopped (context cancelled)" right after "started" and the board never
	// received a single tasks.* or timeline.updates message (found 2026-09-21).
	// The streams now live as long as the TaskManager; Close() ends them.
	streamCtx    context.Context
	streamCancel context.CancelFunc

	// runbookProgress holds the newest runbooks.progress event per runbook
	// (runbooks.go).
	runbookProgress *runbookProgressTracker

	// wellQ holds inbound cards that arrived while the Well was down, in
	// order, at most wellQueueMax. They are not on the board: a card is
	// shown once the Well has saved it (REV-5).
	qmu   sync.Mutex
	wellQ []inbound
}

// NewTaskManager creates a task manager with Wotan client and optional task store.
// If store is nil, TaskManager works in-memory only (no persistence across restarts).
func NewTaskManager(client WotanClient, broadcast func(string, interface{}), store TaskStore) (*TaskManager, error) {
	if client == nil {
		return nil, ErrNilClient
	}
	if broadcast == nil {
		return nil, errors.New("broadcast function cannot be nil")
	}

	streamCtx, streamCancel := context.WithCancel(context.Background())
	tm := &TaskManager{
		client:          client,
		store:           store,
		tasks:           make(map[string]*Task),
		broadcast:       broadcast,
		timelineManager: NewTimelineManager(broadcast),
		streamCtx:       streamCtx,
		streamCancel:    streamCancel,
		runbookProgress: newRunbookProgressTracker(),
	}

	return tm, nil
}

// Initialize loads initial tasks and subscribes to Wotan
// loadFromStore loads the tasks the Well holds once it answers.
func (tm *TaskManager) loadFromStore() {
	tasks, err := tm.store.GetAllTasks()
	if err != nil {
		log.Error().Err(err).Msg("the Well answered but its tasks did not load")
		return
	}
	tm.mu.Lock()
	for i := range tasks {
		t := tasks[i]
		if _, have := tm.tasks[t.ID]; !have {
			tm.tasks[t.ID] = &t
		}
	}
	n := len(tm.tasks)
	tm.mu.Unlock()
	log.Info().Int("count", n).Msg("loaded tasks from the Well")
}

func (tm *TaskManager) Initialize(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	// Load tasks from the store (the Well). The Genesis cards are the
	// Well's (migration 034); this process carries none. A Well that has
	// not answered yet loads when it does (well_wait.go); until then the
	// task routes answer 503.
	if g, ok := tm.store.(*wellGate); ok && !g.ready() {
		log.Warn().Msg("the Well is not answering: tasks load when it does")
		g.OnReady(func() {
			tm.loadFromStore()
			tm.drainWellQueue()
		})
	} else if tm.store != nil {
		// Load from the Well: persisted state survives restarts
		storeTasks, err := tm.store.GetAllTasks()
		if err != nil {
			// Read-only: the board is not what the store holds, so an
			// edit must not be written over a stored row.
			log.Error().Err(err).Msg("store load failed: empty read-only board")
			tm.store = nil
		} else {
			for i := range storeTasks {
				task := &storeTasks[i]
				tm.tasks[task.ID] = task
			}
			log.Info().
				Int("count", len(tm.tasks)).
				Msg("loaded tasks from the Well")
		}
	}

	if tm.store == nil {
		log.Warn().Msg("no store: empty read-only board")
	}

	// Subscribe to task updates
	if err := tm.subscribeToTasks(ctx); err != nil {
		log.Error().Err(err).Msg("failed to subscribe to wotan tasks")
		return fmt.Errorf("subscribe tasks: %w", err)
	}

	// Subscribe to timeline updates - THE META MOMENT
	if err := tm.subscribeToTimeline(ctx); err != nil {
		log.Warn().Err(err).Msg("failed to subscribe to timeline updates (non-fatal)")
		// Non-fatal: Kanban can work without timeline integration
	}

	// Per-step runbook progress (runbooks.go). Non-fatal: the Runbooks view
	// works without it, minus step k/n.
	if err := tm.subscribeToRunbookProgress(ctx); err != nil {
		log.Warn().Err(err).Msg("failed to subscribe to runbooks.progress (non-fatal)")
	}

	return nil
}

// subscribeToTasks subscribes to all task topics
func (tm *TaskManager) subscribeToTasks(ctx context.Context) error {
	if ctx == nil {
		return ErrNilContext
	}

	// Subscribe to task events
	sub, err := tm.client.Subscribe(ctx, TopicTasks, "kanban-app")
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSubscribeFailed, err)
	}

	log.Info().
		Str("topic", sub.Topic).
		Str("status", sub.Status).
		Str("subscriber_id", sub.SubscriberID).
		Msg("subscribed to wotan topic")

	// Join the topics this manager publishes to. Every Wotan client refuses
	// to publish to a topic it has not joined, and the "tasks.*" pattern
	// above is not a join of tasks.created: every task create, update and
	// delete failed "not subscribed to topic" and never reached Wotan. (The
	// tests joined these topics themselves, so they never saw it.)
	for _, topic := range []string{TopicTasksCreated, TopicTasksUpdated, TopicTasksDeleted} {
		if _, err := tm.client.Subscribe(ctx, topic, "kanban-app"); err != nil {
			log.Warn().Err(err).Str("topic", topic).Msg("failed to join wotan publish topic")
		}
	}

	tm.subMu.Lock()
	tm.subscribed = true
	tm.subMu.Unlock()

	// Start message stream on the manager's own lifetime, not the caller's
	// (possibly short-lived) ctx.
	go tm.streamMessages(tm.streamCtx)

	return nil
}

// subscribeToTimeline subscribes to timeline updates from Timeguru
// This is THE META MOMENT - Kanban tracking its own timeline
func (tm *TaskManager) subscribeToTimeline(ctx context.Context) error {
	if ctx == nil {
		return ErrNilContext
	}

	// Subscribe to timeline updates
	sub, err := tm.client.Subscribe(ctx, TopicTimelineUpdates, "kanban-app-timeline")
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSubscribeFailed, err)
	}

	log.Info().
		Str("topic", sub.Topic).
		Str("status", sub.Status).
		Str("subscriber_id", sub.SubscriberID).
		Msg("subscribed to timeline updates - THE META MOMENT BEGINS")

	tm.subMu.Lock()
	tm.timelineSubscribed = true
	tm.subMu.Unlock()

	// Start timeline message stream — same lifetime rule as streamMessages.
	go tm.streamTimelineMessages(tm.streamCtx)

	return nil
}

// streamTimelineMessages listens for timeline updates from Wotan
func (tm *TaskManager) streamTimelineMessages(ctx context.Context) {
	msgCh, err := tm.client.StreamMessages(ctx, TopicTimelineUpdates)
	if err != nil {
		log.Error().
			Err(err).
			Msg("failed to start timeline message stream")
		return
	}

	log.Info().
		Str("topic", TopicTimelineUpdates).
		Msg("started timeline message stream - THE META MOMENT IS LIVE")

	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("timeline message stream stopped (context cancelled)")
			return

		case msg, ok := <-msgCh:
			if !ok {
				log.Warn().Msg("timeline message channel closed")
				return
			}

			// Process timeline update
			if err := tm.handleTimelineMessage(msg); err != nil {
				log.Error().
					Err(err).
					Str("message_id", msg.MessageID).
					Msg("failed to handle timeline message")
			}
		}
	}
}

// handleTimelineMessage processes a timeline update from Wotan
func (tm *TaskManager) handleTimelineMessage(msg *wotanClient.Message) error {
	if msg == nil {
		return errors.New("message cannot be nil")
	}

	log.Info().
		Str("message_id", msg.MessageID).
		Int64("seq", msg.Seq).
		Msg("received timeline update from Timeguru")

	// Delegate to TimelineManager
	if tm.timelineManager != nil {
		return tm.timelineManager.HandleTimelineUpdate([]byte(msg.Payload))
	}

	return nil
}

// GetTimelineTasks returns tasks derived from the timeline
func (tm *TaskManager) GetTimelineTasks() []*Task {
	if tm.timelineManager == nil {
		return nil
	}
	return tm.timelineManager.GetTimelineTasks()
}

// GetTimeline returns the current timeline
func (tm *TaskManager) GetTimeline() *Timeline {
	if tm.timelineManager == nil {
		return nil
	}
	return tm.timelineManager.GetTimeline()
}

// IsTimelineSubscribed returns timeline subscription status
func (tm *TaskManager) IsTimelineSubscribed() bool {
	tm.subMu.RLock()
	defer tm.subMu.RUnlock()
	return tm.timelineSubscribed
}

// streamMessages listens for Wotan messages and updates tasks
func (tm *TaskManager) streamMessages(ctx context.Context) {
	msgCh, err := tm.client.StreamMessages(ctx, TopicTasks)
	if err != nil {
		log.Error().
			Err(err).
			Msg("failed to start message stream")
		return
	}

	log.Info().
		Str("topic", TopicTasks).
		Msg("started wotan message stream")

	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("message stream stopped (context cancelled)")
			return

		case msg, ok := <-msgCh:
			if !ok {
				log.Warn().Msg("message channel closed")
				return
			}

			if err := tm.handleMessage(msg); err != nil {
				log.Error().
					Err(err).
					Str("message_id", msg.MessageID).
					Str("topic", msg.Topic).
					Msg("failed to handle message")
			}
		}
	}
}

// handleMessage processes a Wotan message
func (tm *TaskManager) handleMessage(msg *wotanClient.Message) error {
	if msg == nil {
		return errors.New("message cannot be nil")
	}

	var task Task
	if err := json.Unmarshal([]byte(msg.Payload), &task); err != nil {
		return fmt.Errorf("unmarshal task: %w", err)
	}

	if err := tm.validateTask(&task); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidTask, err)
	}

	// Determine event type from topic
	var eventType string
	switch msg.Topic {
	case TopicTasksCreated:
		eventType = "task.created"
	case TopicTasksUpdated:
		eventType = "task.updated"
	case TopicTasksDeleted:
		eventType = "task.deleted"
	default:
		// Infer from task existence
		eventType = "task.created"
		if tm.taskExists(task.ID) {
			eventType = "task.updated"
		}
	}
	queued, err := tm.applyInbound(inbound{event: eventType, task: task})
	if err != nil {
		return err
	}
	if queued {
		log.Warn().
			Str("event", eventType).
			Str("task_id", task.ID).
			Str("message_id", msg.MessageID).
			Int("well_queued", tm.WellQueued()).
			Msg("the Well is down: inbound card queued, not shown until it is saved")
		return nil
	}

	log.Info().
		Str("event", eventType).
		Str("task_id", task.ID).
		Str("message_id", msg.MessageID).
		Msg("processed wotan message")

	return nil
}

// applyInbound saves an inbound card to the store first, then puts it on
// the board and broadcasts it. While the Well is down the card is queued
// (queued true), up to wellQueueMax; past that, or on any other store
// error, it is refused and the board does not change. Without a store
// (tests, a board whose load failed) the board changes in memory only.
func (tm *TaskManager) applyInbound(in inbound) (queued bool, err error) {
	task := in.task
	if tm.store != nil {
		var serr error
		if in.event == "task.deleted" {
			serr = tm.store.DeleteTask(task.ID)
		} else {
			serr = tm.store.SaveTask(&task)
		}
		if errors.Is(serr, errWellUnavailable) {
			tm.qmu.Lock()
			if len(tm.wellQ) >= wellQueueMax {
				tm.qmu.Unlock()
				return false, fmt.Errorf("inbound %s %s refused, %d already wait: %w", in.event, task.ID, wellQueueMax, errWellUnavailable)
			}
			tm.wellQ = append(tm.wellQ, in)
			tm.qmu.Unlock()
			// The Well may have arrived between the save and the queue.
			if g, ok := tm.store.(*wellGate); ok && g.ready() {
				tm.drainWellQueue()
			}
			return true, nil
		}
		if serr != nil {
			return false, fmt.Errorf("persist inbound %s %s: %w", in.event, task.ID, serr)
		}
	}
	switch in.event {
	case "task.deleted":
		tm.deleteTask(task.ID)
	case "task.updated":
		if tm.taskExists(task.ID) {
			tm.updateTask(&task)
		} else {
			tm.addTask(&task)
		}
	default:
		tm.addTask(&task)
	}
	tm.broadcast(in.event, &task)
	return false, nil
}

// drainWellQueue applies the queued inbound cards in order, once the Well
// answers.
func (tm *TaskManager) drainWellQueue() {
	tm.qmu.Lock()
	q := tm.wellQ
	tm.wellQ = nil
	tm.qmu.Unlock()
	for _, in := range q {
		if _, err := tm.applyInbound(in); err != nil {
			log.Error().Err(err).Str("task_id", in.task.ID).Msg("queued inbound card not saved")
		}
	}
	if len(q) > 0 {
		log.Info().Int("count", len(q)).Msg("the Well answered: queued inbound cards saved")
	}
}

// CreateTask creates a new task and publishes to Wotan
func (tm *TaskManager) CreateTask(ctx context.Context, task *Task) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if task == nil {
		return ErrInvalidTask
	}
	if task.ID == "" {
		return ErrEmptyTaskID
	}

	if err := tm.validateTask(task); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidTask, err)
	}

	// Check if task already exists
	if tm.taskExists(task.ID) {
		return ErrTaskAlreadyExists
	}

	// Set timestamps
	now := time.Now()
	task.CreatedAt = now
	task.UpdatedAt = now

	// Persist first. A store failure used to be logged and the create
	// answered 201 anyway: the card showed until the next restart, then was
	// gone.
	if tm.store != nil {
		if err := tm.store.SaveTask(task); err != nil {
			log.Error().Err(err).Str("task_id", task.ID).Msg("failed to persist task to SQLite L1")
			return fmt.Errorf("%w: %v", ErrPersistFailed, err)
		}
	}

	// Add to local map
	tm.addTask(task)

	// Publish to Wotan L2 (best-effort async — don't fail the create if bus is down)
	// Snapshot task to avoid data race with caller mutating the pointer after return
	taskSnap := *task
	tm.inflight.Add(1)
	go func() {
		defer tm.inflight.Done()
		if err := tm.publishTask(ctx, TopicTasksCreated, &taskSnap); err != nil {
			log.Warn().
				Err(err).
				Str("task_id", taskSnap.ID).
				Str("topic", TopicTasksCreated).
				Msg("failed to publish task creation to wotan (local create persisted)")
		}
	}()

	return nil
}

// UpdateTask updates an existing task and publishes to Wotan
func (tm *TaskManager) UpdateTask(ctx context.Context, task *Task) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if task == nil {
		return ErrInvalidTask
	}
	if task.ID == "" {
		return ErrEmptyTaskID
	}

	if err := tm.validateTask(task); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidTask, err)
	}

	// Check if task exists
	existing := tm.getTask(task.ID)
	if existing == nil {
		return ErrTaskNotFound
	}

	// An update does not change when the task was created. A PUT body
	// without created_at used to zero it on the board (the store kept its
	// own, so the two disagreed until restart); one with created_at
	// rewrote history.
	task.CreatedAt = existing.CreatedAt
	task.UpdatedAt = time.Now()

	// Persist first, as in CreateTask.
	if tm.store != nil {
		if err := tm.store.SaveTask(task); err != nil {
			log.Error().Err(err).Str("task_id", task.ID).Msg("failed to persist task update to SQLite L1")
			return fmt.Errorf("%w: %v", ErrPersistFailed, err)
		}
	}

	// Update local map
	tm.updateTask(task)

	// Publish to Wotan L2 (best-effort async — don't fail the update if bus is down)
	// Snapshot task to avoid data race with caller mutating the pointer after return
	taskSnap := *task
	tm.inflight.Add(1)
	go func() {
		defer tm.inflight.Done()
		if err := tm.publishTask(ctx, TopicTasksUpdated, &taskSnap); err != nil {
			log.Warn().
				Err(err).
				Str("task_id", taskSnap.ID).
				Str("topic", TopicTasksUpdated).
				Msg("failed to publish task update to wotan (local update persisted)")
		}
	}()

	return nil
}

// DeleteTask deletes a task and publishes to Wotan
func (tm *TaskManager) DeleteTask(ctx context.Context, taskID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if taskID == "" {
		return ErrEmptyTaskID
	}

	// Check if task exists
	task := tm.getTask(taskID)
	if task == nil {
		return ErrTaskNotFound
	}

	// Delete from the store first, as in CreateTask: a failed delete used to
	// answer 200 and the card came back on restart. Absent from the store
	// already is deleted.
	if tm.store != nil {
		if err := tm.store.DeleteTask(taskID); err != nil && !errors.Is(err, ErrStoreNotFound) {
			log.Error().Err(err).Str("task_id", taskID).Msg("failed to delete task from SQLite L1")
			return fmt.Errorf("%w: %v", ErrPersistFailed, err)
		}
	}

	// Delete from local map
	tm.deleteTask(taskID)

	// Publish to Wotan L2 (best-effort async — don't fail the delete if bus is down)
	// Snapshot task to avoid data race with caller mutating the pointer after return
	taskSnap := *task
	tm.inflight.Add(1)
	go func() {
		defer tm.inflight.Done()
		if err := tm.publishTask(ctx, TopicTasksDeleted, &taskSnap); err != nil {
			log.Warn().
				Err(err).
				Str("task_id", taskSnap.ID).
				Str("topic", TopicTasksDeleted).
				Msg("failed to publish task deletion to wotan (local delete persisted)")
		}
	}()

	return nil
}

// GetTask retrieves a task by ID
func (tm *TaskManager) GetTask(taskID string) (*Task, error) {
	if taskID == "" {
		return nil, ErrEmptyTaskID
	}

	task := tm.getTask(taskID)
	if task == nil {
		return nil, ErrTaskNotFound
	}

	// A copy: handleUpdateTaskByID merges a patch into what this returns,
	// and that used to edit the board's own card, unlocked, before the store
	// had accepted anything.
	taskCopy := *task
	return &taskCopy, nil
}

// GetAllTasks retrieves all tasks
func (tm *TaskManager) GetAllTasks() []*Task {
	tm.mu.RLock()
	defer tm.mu.RUnlock()

	tasks := make([]*Task, 0, len(tm.tasks))
	for _, task := range tm.tasks {
		tasks = append(tasks, task)
	}

	return tasks
}

// IsSubscribed returns subscription status
func (tm *TaskManager) IsSubscribed() bool {
	tm.subMu.RLock()
	defer tm.subMu.RUnlock()
	return tm.subscribed
}

// Close gracefully shuts down TaskManager.
// Drains inflight Wotan publishes (5s timeout), then closes the client.
func (tm *TaskManager) Close() error {
	if tm.streamCancel != nil {
		tm.streamCancel()
	}
	if tm.client == nil {
		return ErrNilClient
	}

	// Wait for inflight publishes to complete (or timeout)
	done := make(chan struct{})
	go func() {
		tm.inflight.Wait()
		close(done)
	}()

	select {
	case <-done:
		log.Info().Msg("all inflight Wotan publishes drained")
	case <-time.After(5 * time.Second):
		log.Warn().Msg("timed out waiting for inflight Wotan publishes (5s) — closing anyway")
	}

	return tm.client.Close()
}

// ============================================================================
// INTERNAL HELPERS
// ============================================================================

func (tm *TaskManager) publishTask(ctx context.Context, topic string, task *Task) error {
	if topic == "" {
		return ErrEmptyTopic
	}
	if task == nil {
		return ErrInvalidTask
	}

	payload, err := json.Marshal(task)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrMarshalFailed, err)
	}

	if err := tm.client.Publish(ctx, topic, payload); err != nil {
		return fmt.Errorf("%w: %v", ErrPublishFailed, err)
	}

	log.Info().
		Str("topic", topic).
		Str("task_id", task.ID).
		Int("payload_size", len(payload)).
		Msg("published task to wotan")

	return nil
}

func (tm *TaskManager) addTask(task *Task) {
	if task == nil || task.ID == "" {
		return
	}

	tm.mu.Lock()
	defer tm.mu.Unlock()
	// Store a copy to prevent external modifications affecting stored data
	taskCopy := *task
	tm.tasks[task.ID] = &taskCopy
}

func (tm *TaskManager) updateTask(task *Task) {
	if task == nil || task.ID == "" {
		return
	}

	tm.mu.Lock()
	defer tm.mu.Unlock()
	// Store a copy to prevent external modifications affecting stored data
	taskCopy := *task
	tm.tasks[task.ID] = &taskCopy
}

func (tm *TaskManager) deleteTask(taskID string) {
	if taskID == "" {
		return
	}

	tm.mu.Lock()
	defer tm.mu.Unlock()
	delete(tm.tasks, taskID)
}

func (tm *TaskManager) getTask(taskID string) *Task {
	if taskID == "" {
		return nil
	}

	tm.mu.RLock()
	defer tm.mu.RUnlock()
	return tm.tasks[taskID]
}

func (tm *TaskManager) taskExists(taskID string) bool {
	if taskID == "" {
		return false
	}

	tm.mu.RLock()
	defer tm.mu.RUnlock()
	_, exists := tm.tasks[taskID]
	return exists
}

// validateTask validates task fields
func (tm *TaskManager) validateTask(task *Task) error {
	if task == nil {
		return errors.New("task cannot be nil")
	}
	if task.ID == "" {
		return errors.New("task.ID cannot be empty")
	}
	if task.Title == "" {
		return errors.New("task.Title cannot be empty")
	}
	if task.Status == "" {
		return errors.New("task.Status cannot be empty")
	}

	// Validate status enum
	validStatuses := map[string]bool{
		"todo":        true,
		"in-progress": true,
		"review":      true,
		"done":        true,
	}
	if !validStatuses[task.Status] {
		return fmt.Errorf("invalid status: %s (must be todo, in-progress, or done)", task.Status)
	}

	// Validate progress range
	if task.Progress < 0 || task.Progress > 100 {
		return fmt.Errorf("invalid progress: %d (must be 0-100)", task.Progress)
	}

	return nil
}
