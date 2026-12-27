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

	"unheaded/pkg/database"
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
	event  string // task.created, task.updated, task.deleted
	task   Task
	change database.CardChange // the fields the message names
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
	store  TaskStore // the Well; nil: the copy alone (tests)

	boardCopy // the cards as this process last read them (boardcopy.go)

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
		boardCopy:       boardCopy{tasks: make(map[string]*Task)},
		broadcast:       broadcast,
		timelineManager: NewTimelineManager(broadcast),
		streamCtx:       streamCtx,
		streamCancel:    streamCancel,
		runbookProgress: newRunbookProgressTracker(),
	}

	return tm, nil
}

// loadFromStore makes the copy what the store holds.
func (tm *TaskManager) loadFromStore() error {
	gen := tm.generation()
	tasks, err := tm.store.GetAllTasks()
	if err != nil {
		tm.loadFailed(true)
		return err
	}
	if _, _, ok := tm.replace(tasks, gen); ok {
		log.Info().Int("count", len(tasks)).Msg("loaded tasks from the Well")
	}
	return nil
}

// Initialize loads initial tasks and subscribes to Wotan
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
			if err := tm.loadFromStore(); err != nil {
				log.Error().Err(err).Msg("the Well answered but its tasks did not load")
			}
			tm.drainWellQueue()
		})
	} else if tm.store != nil {
		// Read-only until a read succeeds (wellSync tries again): the
		// board is not what the store holds.
		if err := tm.loadFromStore(); err != nil {
			log.Error().Err(err).Msg("store load failed: empty read-only board")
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

	var fields cardFields
	if err := json.Unmarshal([]byte(msg.Payload), &fields); err != nil {
		return fmt.Errorf("unmarshal task: %w", err)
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
		if tm.get(task.ID) != nil {
			eventType = "task.updated"
		}
	}
	queued, err := tm.applyInbound(inbound{event: eventType, task: task, change: fields.change()})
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

// writer is where a write goes: the store, or the copy alone without one.
func (tm *TaskManager) writer() cardWriter {
	if tm.store != nil {
		return tm.store
	}
	return &tm.boardCopy
}

// applyInbound applies a tasks.* message under the rule of every writer: its
// updated_at is the card as its sender saw it. This process hears its own
// saves back, late and after others have written: such an old copy changes
// nothing, creates no card that is gone and revives none that was deleted.
//
// What the store takes goes on the board and to the pages. While the Well is
// down the message is queued (queued true), up to wellQueueMax; past that, or
// on any other store error, it is refused and the board does not change.
func (tm *TaskManager) applyInbound(in inbound) (queued bool, err error) {
	saved, err := tm.writeInbound(in)
	var moved *cardConflict
	switch {
	case errors.Is(err, errWellUnavailable):
		tm.qmu.Lock()
		if len(tm.wellQ) >= wellQueueMax {
			tm.qmu.Unlock()
			return false, fmt.Errorf("inbound %s %s refused, %d already wait: %w", in.event, in.task.ID, wellQueueMax, errWellUnavailable)
		}
		tm.wellQ = append(tm.wellQ, in)
		tm.qmu.Unlock()
		// The Well may have arrived between the write and the queue.
		if g, ok := tm.store.(*wellGate); ok && g.ready() {
			tm.drainWellQueue()
		}
		return true, nil
	case errors.As(err, &moved), errors.Is(err, ErrStoreExists), errors.Is(err, ErrStoreNotFound):
		log.Debug().Str("event", in.event).Str("task_id", in.task.ID).Str("reason", err.Error()).Msg("inbound card is an old copy: not applied")
		return false, nil
	case err != nil:
		return false, fmt.Errorf("persist inbound %s %s: %w", in.event, in.task.ID, err)
	}
	switch {
	case saved == nil: // the board has it already
	case in.event == "task.deleted":
		tm.drop(saved.ID)
		tm.broadcast(in.event, saved)
	default:
		tm.put(saved)
		tm.broadcast(in.event, saved)
	}
	return false, nil
}

// writeInbound writes what the message changes: nil when that is nothing.
func (tm *TaskManager) writeInbound(in inbound) (*Task, error) {
	w := tm.writer()
	switch in.event {
	case "task.deleted":
		return &in.task, w.DeleteTask(in.task.ID, in.task.UpdatedAt)
	case "task.created":
		if in.task.GUID != "" {
			// The Well makes the GUID, so this card was in it once: if it is
			// gone now, somebody removed it.
			return nil, ErrStoreExists
		}
		if err := listName(in.task.ID); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidTask, err)
		}
		return w.CreateTask(&in.task)
	}
	now := tm.get(in.task.ID)
	if tm.store != nil {
		var err error
		if now, err = tm.store.GetTask(in.task.ID); err != nil {
			return nil, err
		}
	}
	if now == nil {
		return nil, ErrStoreNotFound
	}
	change := in.change
	if now.UpdatedAt.Equal(in.task.UpdatedAt) {
		if change = without(change, now); change.Empty() {
			return nil, nil
		}
	}
	return w.ChangeTask(in.task.ID, in.task.UpdatedAt, change)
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
	if tm.get(task.ID) != nil {
		return ErrTaskAlreadyExists
	}

	// Set timestamps
	now := time.Now()
	task.CreatedAt = now
	task.UpdatedAt = now

	// Persist first. A store failure used to be logged and the create
	// answered 201 anyway: the card showed until the next restart, then was
	// gone.
	saved, err := tm.writer().CreateTask(task)
	if errors.Is(err, ErrStoreExists) {
		return ErrTaskAlreadyExists
	}
	if err != nil {
		log.Error().Err(err).Str("task_id", task.ID).Msg("failed to persist task")
		return fmt.Errorf("%w: %w", ErrPersistFailed, err)
	}
	*task = *saved
	tm.put(saved)
	tm.announce(ctx, "task.created", TopicTasksCreated, saved)
	return nil
}

// announce tells the open pages and, best effort and in the background,
// Wotan: a bus that is down does not fail a save. The publish outlives the
// request it comes from, whose context ends with the answer; the client
// bounds it.
func (tm *TaskManager) announce(ctx context.Context, event, topic string, task *Task) {
	tm.broadcast(event, task)
	snap := *task // the caller may change its own after this returns
	ctx = context.WithoutCancel(ctx)
	tm.inflight.Add(1)
	go func() {
		defer tm.inflight.Done()
		if err := tm.publishTask(ctx, topic, &snap); err != nil {
			log.Warn().
				Err(err).
				Str("task_id", snap.ID).
				Str("topic", topic).
				Msg("failed to publish to wotan (saved)")
		}
	}()
}

// writeError turns a store's refusal into the manager's error. A
// *cardConflict passes as it is.
func writeError(taskID string, err error) error {
	var moved *cardConflict
	switch {
	case errors.As(err, &moved):
		return moved
	case errors.Is(err, ErrStoreNotFound):
		return ErrTaskNotFound
	}
	log.Error().Err(err).Str("task_id", taskID).Msg("the store refused a write")
	return fmt.Errorf("%w: %w", ErrPersistFailed, err)
}

// ChangeCard writes the fields c names if the card is still as the writer
// saw it (seen: its updated_at), tells the pages and Wotan, and returns the
// card as stored.
func (tm *TaskManager) ChangeCard(ctx context.Context, taskID string, seen time.Time, c database.CardChange) (*Task, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if taskID == "" {
		return nil, ErrEmptyTaskID
	}
	saved, err := tm.writer().ChangeTask(taskID, seen, c)
	if err != nil {
		return nil, tm.refused(taskID, err)
	}
	tm.put(saved)
	tm.announce(ctx, "task.updated", TopicTasksUpdated, saved)
	return saved, nil
}

// DeleteCard deletes a card that is still as the writer saw it.
func (tm *TaskManager) DeleteCard(ctx context.Context, taskID string, seen time.Time) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if taskID == "" {
		return ErrEmptyTaskID
	}
	task := tm.get(taskID)
	if task == nil {
		task = &Task{ID: taskID}
	}
	if err := tm.writer().DeleteTask(taskID, seen); err != nil {
		return tm.refused(taskID, err)
	}
	tm.drop(taskID)
	tm.announce(ctx, "task.deleted", TopicTasksDeleted, task)
	return nil
}

// refused is writeError, and the board shows what the refusal found.
func (tm *TaskManager) refused(taskID string, err error) error {
	err = writeError(taskID, err)
	tm.showFound(err, tm.broadcast)
	return err
}

// GetTask retrieves a task by ID
func (tm *TaskManager) GetTask(taskID string) (*Task, error) {
	if taskID == "" {
		return nil, ErrEmptyTaskID
	}

	task := tm.get(taskID)
	if task == nil {
		return nil, ErrTaskNotFound
	}
	return task, nil
}

// GetAllTasks retrieves all tasks
func (tm *TaskManager) GetAllTasks() []*Task { return tm.all() }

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

	return validateFields(&task.Status, &task.Progress)
}

// validateFields checks a status and a progress; nil is a field not given.
func validateFields(status *string, progress *int) error {
	validStatuses := map[string]bool{
		"todo":        true,
		"in-progress": true,
		"review":      true,
		"done":        true,
	}
	if status != nil && !validStatuses[*status] {
		return fmt.Errorf("invalid status: %s (must be todo, in-progress, review or done)", *status)
	}
	if progress != nil && (*progress < 0 || *progress > 100) {
		return fmt.Errorf("invalid progress: %d (must be 0-100)", *progress)
	}
	return nil
}
