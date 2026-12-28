// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package champion

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type unreadableKanban struct{ *mockKanbanStore }

func (unreadableKanban) GetTask(context.Context, string) (*KanbanTask, error) {
	return nil, errStoreDown
}

type fullSnapshots struct{ *mockSnapshotStore }

func (fullSnapshots) SaveSnapshot(context.Context, int64, string, string, string, string, map[string]string) error {
	return errStoreDown
}

// A card is changed only when it was read and kept first, and the caller and
// the action log are told why not.
func TestUpdateKanbanTask_NoSnapshotNoChange(t *testing.T) {
	for name, set := range map[string]func(*Champion, *mockKanbanStore){
		"not read": func(c *Champion, k *mockKanbanStore) {
			c.WithKanbanStore(unreadableKanban{k}).WithSnapshotStore(newMockSnapshotStore())
		},
		"not read, no snapshot store": func(c *Champion, k *mockKanbanStore) { c.WithKanbanStore(unreadableKanban{k}) },
		"not kept": func(c *Champion, k *mockKanbanStore) {
			c.WithKanbanStore(k).WithSnapshotStore(fullSnapshots{newMockSnapshotStore()})
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, store := newTestChampion(t)
			k := newMockKanbanStore()
			k.tasks["1"] = &KanbanTask{ID: "1", Status: "todo"}
			set(c, k)
			err := c.UpdateKanbanTask(context.Background(), "1", map[string]any{"status": "done"})
			if !errors.Is(err, errStoreDown) || !strings.Contains(err.Error(), "nothing changed") {
				t.Errorf("err = %v", err)
			}
			if k.tasks["1"].Status != "todo" {
				t.Error("the card was changed")
			}
			if len(store.actions) != 1 || store.actions[0].Status != "failed" || !strings.Contains(store.actions[0].Error, "nothing changed") {
				t.Errorf("action log %+v", store.actions)
			}
		})
	}
}

func TestUpdateKanbanTask_NoActionNoChange(t *testing.T) {
	c, err := New(Config{ProjectRoot: t.TempDir()}, nil)
	if err != nil {
		t.Skip("a Champion needs an action store:", err)
	}
	k := newMockKanbanStore()
	k.tasks["1"] = &KanbanTask{ID: "1", Status: "todo"}
	c.WithKanbanStore(k).WithSnapshotStore(newMockSnapshotStore())
	if err := c.UpdateKanbanTask(context.Background(), "1", map[string]any{"status": "done"}); err == nil || k.tasks["1"].Status != "todo" {
		t.Errorf("err = %v, card %+v", err, k.tasks["1"])
	}
}
