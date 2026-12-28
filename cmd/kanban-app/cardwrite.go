// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/database"
	"unheaded/pkg/httputil"
)

// A change to a card over HTTP. PUT names the fields it changes and
// updated_at, the card as its writer read it; DELETE and restore take
// updated_at as a query parameter. The answers a writer must know:
//
//	428  no updated_at: nothing says which card the writer saw
//	409  the card is no longer that one: nothing saved, "task" is the card
//	     as it is now and "reason" is changed, deleted or archived
//	503  the Well does not answer: read-only

// cardFields is a PUT body, and what a tasks.* message names: a field that
// is not there stays as the Well holds it.
type cardFields struct {
	ID          string     `json:"id"`
	Title       *string    `json:"title"`
	Description *string    `json:"description"`
	Status      *string    `json:"status"`
	Type        *string    `json:"type"`
	Owner       *string    `json:"owner"`
	Progress    *float64   `json:"progress"`
	UpdatedAt   *time.Time `json:"updated_at"`
}

// change is the fields named. An empty title, status or type names nothing:
// a card always has one.
func (f cardFields) change() database.CardChange {
	filled := func(s *string) *string {
		if s != nil && *s == "" {
			return nil
		}
		return s
	}
	c := database.CardChange{Title: filled(f.Title), Description: f.Description, Status: filled(f.Status), Type: filled(f.Type), Owner: f.Owner}
	if f.Progress != nil {
		n := int(*f.Progress)
		c.Progress = &n
	}
	return c
}

func (f cardFields) seen() time.Time {
	if f.UpdatedAt == nil {
		return time.Time{}
	}
	return *f.UpdatedAt
}

func decodeCardFields(w http.ResponseWriter, r *http.Request) (f cardFields, ok bool) {
	if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
		http.Error(w, fmt.Sprintf("Invalid JSON: %v", err), http.StatusBadRequest)
		return f, false
	}
	return f, true
}

// handleUpdateTask is PUT /api/v1/tasks: the body names the card, its title
// and its status, and any other field it changes.
func (s *Server) handleUpdateTask(w http.ResponseWriter, r *http.Request) {
	f, ok := decodeCardFields(w, r)
	if !ok {
		return
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	if err := validateTaskInput(&Task{ID: f.ID, Title: str(f.Title), Status: str(f.Status), Description: str(f.Description)}); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.updateCard(w, r, f.ID, f)
}

// handleUpdateTaskByID is PUT /api/v1/tasks/{id}.
func (s *Server) handleUpdateTaskByID(w http.ResponseWriter, r *http.Request, taskID string) {
	if f, ok := decodeCardFields(w, r); ok {
		s.updateCard(w, r, taskID, f)
	}
}

func (s *Server) updateCard(w http.ResponseWriter, r *http.Request, taskID string, f cardFields) {
	c := f.change()
	if err := validateFields(c.Status, c.Progress); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if c.Empty() {
		http.Error(w, "no field to change", http.StatusBadRequest)
		return
	}
	if err := tooLong(c.Title, c.Description, s.boardCopy().get(taskID)); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !s.saysWhatItSaw(w, taskID, f.seen()) {
		return
	}
	task, err := s.changeCard(r.Context(), taskID, f.seen(), c)
	if err != nil {
		s.writeRefused(w, r, taskID, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{"task": task})
}

// handleDeleteTask is DELETE /api/v1/tasks?id=.
func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	taskID := r.URL.Query().Get("id")
	if taskID == "" {
		http.Error(w, "Missing 'id' query parameter", http.StatusBadRequest)
		return
	}
	s.handleDeleteTaskByID(w, r, taskID)
}

// handleDeleteTaskByID is DELETE /api/v1/tasks/{id}.
func (s *Server) handleDeleteTaskByID(w http.ResponseWriter, r *http.Request, taskID string) {
	seen, ok := s.seenParam(w, r, taskID)
	if !ok {
		return
	}
	if err := s.deleteCard(r.Context(), taskID, seen); err != nil {
		s.writeRefused(w, r, taskID, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{"deleted": true, "task_id": taskID})
}

// handleRestoreTask un-deletes or un-archives a task: the one way a card
// comes back.
func (s *Server) handleRestoreTask(w http.ResponseWriter, r *http.Request, taskID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	a, ok := s.store.(archiveStore)
	if !ok {
		http.Error(w, "Restore not available without PostgreSQL", http.StatusNotImplemented)
		return
	}
	seen, ok := s.seenParam(w, r, taskID)
	if !ok {
		return
	}
	task, err := a.RestoreTask(taskID, seen)
	if errors.Is(err, errNoArchive) {
		http.Error(w, "Restore not available without PostgreSQL", http.StatusNotImplemented)
		return
	}
	if err != nil {
		s.writeRefused(w, r, taskID, err)
		return
	}
	s.boardCopy().put(task)
	s.broadcastUpdate("task.created", task)
	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{"restored": true, "task_id": taskID, "task": task})
}

// handleDeletedTasks returns soft-deleted tasks.
func (s *Server) handleDeletedTasks(w http.ResponseWriter, r *http.Request) {
	s.writeArchive(w, r, archiveStore.GetDeletedTasks)
}

// handleArchivedTasks returns archived tasks.
func (s *Server) handleArchivedTasks(w http.ResponseWriter, r *http.Request) {
	s.writeArchive(w, r, archiveStore.GetArchivedTasks)
}

// archivePath is a list of cards that are off the board.
func archivePath(p string) bool {
	p = path.Clean(p)
	return p == "/api/v1/tasks/deleted" || p == "/api/v1/tasks/archived"
}

// archiveBehindLogin is the service's auth in front of h. Every read is open
// but the lists of deleted and archived cards: what somebody took off the
// board is for whoever has a login, a reader's role included. With auth off
// there is no login to ask for.
func (s *Server) archiveBehindLogin(h http.Handler, cfg auth.ServiceAuthConfig, routes auth.ServiceRoutes) (http.Handler, error) {
	open, err := auth.NewServiceHandler(h, cfg, routes)
	if err != nil || !cfg.Enabled {
		return open, err
	}
	s.archiveNeedsLogin = true
	routes.OpenReads, routes.OpenPaths = nil, nil
	closed, err := auth.NewServiceHandler(h, cfg, routes)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if archivePath(r.URL.Path) {
			closed.ServeHTTP(w, r)
			return
		}
		open.ServeHTTP(w, r)
	}), nil
}

// writeArchive answers a list only the Well has; another store's is empty.
func (s *Server) writeArchive(w http.ResponseWriter, r *http.Request, list func(archiveStore) ([]Task, error)) {
	if s.archiveNeedsLogin && auth.IdentityFromContext(r.Context()) == nil {
		// archiveBehindLogin lets nobody here without one; asked again so
		// that a new way in is shut, not open.
		httputil.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "log in to see deleted and archived cards"})
		return
	}
	out := []Task{}
	if a, ok := s.store.(archiveStore); ok {
		tasks, err := list(a)
		if err != nil && !errors.Is(err, errNoArchive) {
			log.Error().Err(err).Msg("archive read failed")
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		out = append(out, tasks...)
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{"tasks": out, "count": len(out)})
}

// seenParam reads updated_at from the query.
func (s *Server) seenParam(w http.ResponseWriter, r *http.Request, taskID string) (time.Time, bool) {
	var seen time.Time
	if v := r.URL.Query().Get("updated_at"); v != "" {
		var err error
		if seen, err = time.Parse(time.RFC3339Nano, v); err != nil {
			http.Error(w, "updated_at is not an RFC 3339 time", http.StatusBadRequest)
			return seen, false
		}
	}
	return seen, s.saysWhatItSaw(w, taskID, seen)
}

// saysWhatItSaw refuses a write that does not say which card its writer saw:
// 404 when there is no such card, else 428.
func (s *Server) saysWhatItSaw(w http.ResponseWriter, taskID string, seen time.Time) bool {
	if !seen.IsZero() {
		return true
	}
	missing := s.boardCopy().get(taskID) == nil
	if s.store != nil && missing {
		_, err := s.store.GetTask(taskID)
		if err != nil {
			storeReadFailed(w, taskID, err)
			return false
		}
	} else if missing {
		http.Error(w, "Task not found", http.StatusNotFound)
		return false
	}
	httputil.WriteJSON(w, http.StatusPreconditionRequired, map[string]string{
		"error": "say which card you saw: send updated_at as GET /api/v1/tasks/{id} gave it (an open page: reload it)"})
	return false
}

// changeCard and deleteCard write through the TaskManager, or on the
// standalone board straight to the store.
func (s *Server) changeCard(ctx context.Context, taskID string, seen time.Time, c database.CardChange) (*Task, error) {
	if s.taskManager != nil {
		return s.taskManager.ChangeCard(ctx, taskID, seen, c)
	}
	if s.store == nil {
		return nil, errWellUnavailable
	}
	task, err := s.store.ChangeTask(taskID, seen, c)
	if err != nil {
		err = writeError(taskID, err)
		s.copy.showFound(err, s.broadcastUpdate)
		return nil, err
	}
	s.copy.put(task)
	s.broadcastUpdate("task.updated", task)
	return task, nil
}

func (s *Server) deleteCard(ctx context.Context, taskID string, seen time.Time) error {
	if s.taskManager != nil {
		return s.taskManager.DeleteCard(ctx, taskID, seen)
	}
	if s.store == nil {
		return errWellUnavailable
	}
	if err := s.store.DeleteTask(taskID, seen); err != nil {
		err = writeError(taskID, err)
		s.copy.showFound(err, s.broadcastUpdate)
		return err
	}
	s.copy.drop(taskID)
	s.broadcastUpdate("task.deleted", &Task{ID: taskID})
	return nil
}

// writeRefused answers a write that did not happen.
func (s *Server) writeRefused(w http.ResponseWriter, r *http.Request, taskID string, err error) {
	var moved *cardConflict
	switch {
	case errors.As(err, &moved):
		httputil.WriteJSON(w, http.StatusConflict, map[string]interface{}{"error": moved.Error(), "reason": moved.Reason(), "task": moved.Now})
	case errors.Is(err, ErrTaskNotFound), errors.Is(err, ErrStoreNotFound):
		http.Error(w, "Task not found", http.StatusNotFound)
	case s.wellGone(r.Context(), err):
		writeReadOnly(w, readOnlyReason)
	default:
		log.Error().Err(err).Str("task_id", taskID).Msg("card not saved")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}

// wellGone reports whether a failed write failed because the Well does not
// answer.
func (s *Server) wellGone(ctx context.Context, err error) bool {
	if errors.Is(err, errWellUnavailable) {
		return true
	}
	if s.well == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, wellPollFloor)
	defer cancel()
	return s.well.Ping(ctx) != nil
}

func writeReadOnly(w http.ResponseWriter, reason string) {
	httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]interface{}{"error": reason, "read_only": true})
}
