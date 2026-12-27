// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package store

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMessage_Validate(t *testing.T) {
	tests := []struct {
		name    string
		msg     *Message
		wantErr error
	}{
		{
			name:    "nil message",
			msg:     nil,
			wantErr: ErrInvalidMessage,
		},
		{
			name: "valid message",
			msg: &Message{
				ID:        uuid.New(),
				CreatorID: uuid.New(),
				RoomID:    "general",
				Content:   "Hello, World!",
				Timestamp: time.Now(),
			},
			wantErr: nil,
		},
		{
			name: "zero ID",
			msg: &Message{
				ID:        uuid.Nil,
				CreatorID: uuid.New(),
				RoomID:    "general",
				Content:   "Hello, World!",
				Timestamp: time.Now(),
			},
			wantErr: ErrInvalidMessage,
		},
		{
			name: "zero CreatorID",
			msg: &Message{
				ID:        uuid.New(),
				CreatorID: uuid.Nil,
				RoomID:    "general",
				Content:   "Hello, World!",
				Timestamp: time.Now(),
			},
			wantErr: ErrInvalidMessage,
		},
		{
			name: "empty RoomID",
			msg: &Message{
				ID:        uuid.New(),
				CreatorID: uuid.New(),
				RoomID:    "",
				Content:   "Hello, World!",
				Timestamp: time.Now(),
			},
			wantErr: ErrInvalidMessage,
		},
		{
			name: "empty Content",
			msg: &Message{
				ID:        uuid.New(),
				CreatorID: uuid.New(),
				RoomID:    "general",
				Content:   "",
				Timestamp: time.Now(),
			},
			wantErr: ErrInvalidMessage,
		},
		{
			name: "zero Timestamp",
			msg: &Message{
				ID:        uuid.New(),
				CreatorID: uuid.New(),
				RoomID:    "general",
				Content:   "Hello, World!",
				Timestamp: time.Time{},
			},
			wantErr: ErrInvalidMessage,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.msg.Validate()
			if err != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// Helper function to create valid test messages
func newTestMessage(roomID, content string) *Message {
	return &Message{
		ID:        uuid.New(),
		CreatorID: uuid.New(),
		RoomID:    roomID,
		Content:   content,
		Timestamp: time.Now(),
	}
}

// Benchmark message validation
func BenchmarkMessage_Validate(b *testing.B) {
	msg := &Message{
		ID:        uuid.New(),
		CreatorID: uuid.New(),
		RoomID:    "general",
		Content:   "Hello, World!",
		Timestamp: time.Now(),
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = msg.Validate()
	}
}
