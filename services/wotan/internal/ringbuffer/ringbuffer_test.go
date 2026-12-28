// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package ringbuffer

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Helper function to create a test message
func createTestMessage(roomID, content string) *Message {
	return &Message{
		ID:        uuid.New(),
		CreatorID: uuid.New(),
		RoomID:    roomID,
		Content:   content,
		Timestamp: time.Now(),
	}
}

// Helper function to create a test message with specific fields
func createTestMessageWithFields(id, creatorID uuid.UUID, roomID, content string, timestamp time.Time) *Message {
	return &Message{
		ID:        id,
		CreatorID: creatorID,
		RoomID:    roomID,
		Content:   content,
		Timestamp: timestamp,
	}
}

// TestNew verifies ring buffer initialization
func TestNew(t *testing.T) {
	tests := []struct {
		name         string
		size         int
		expectedSize int
	}{
		{
			name:         "valid size",
			size:         100,
			expectedSize: 100,
		},
		{
			name:         "zero size defaults to 1000",
			size:         0,
			expectedSize: 1000,
		},
		{
			name:         "negative size defaults to 1000",
			size:         -50,
			expectedSize: 1000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rb := New(tt.size)
			if rb == nil {
				t.Fatal("New() returned nil")
			}
			if rb.Size() != tt.expectedSize {
				t.Errorf("Size() = %d, want %d", rb.Size(), tt.expectedSize)
			}
			if rb.Count() != 0 {
				t.Errorf("Count() = %d, want 0", rb.Count())
			}
			if rb.IsWrapping() {
				t.Error("IsWrapping() = true, want false")
			}
		})
	}
}

// TestPush_BasicOperations tests basic push functionality
func TestPush_BasicOperations(t *testing.T) {
	rb := New(5)

	// Push first message
	msg1 := createTestMessage("room1", "message1")
	id, overwritten := rb.Push(msg1)

	if id != msg1.ID {
		t.Errorf("Push() returned ID %v, want %v", id, msg1.ID)
	}
	if overwritten {
		t.Error("Push() overwritten = true, want false for first message")
	}
	if rb.Count() != 1 {
		t.Errorf("Count() = %d, want 1", rb.Count())
	}

	// Push until full
	for i := 2; i <= 5; i++ {
		msg := createTestMessage("room1", "message")
		_, overwritten := rb.Push(msg)
		if overwritten {
			t.Errorf("Push() overwritten = true for message %d, want false", i)
		}
	}

	if rb.Count() != 5 {
		t.Errorf("Count() = %d, want 5", rb.Count())
	}
	if rb.IsWrapping() {
		t.Error("IsWrapping() = true, want false before overwriting")
	}
}

// TestPush_Overwrite tests buffer overwrite behavior
func TestPush_Overwrite(t *testing.T) {
	rb := New(3)

	// Fill the buffer
	msg1 := createTestMessage("room1", "first")
	msg2 := createTestMessage("room1", "second")
	msg3 := createTestMessage("room1", "third")
	rb.Push(msg1)
	rb.Push(msg2)
	rb.Push(msg3)

	// Push one more to trigger overwrite
	msg4 := createTestMessage("room1", "fourth")
	_, overwritten := rb.Push(msg4)

	if !overwritten {
		t.Error("Push() overwritten = false, want true after filling buffer")
	}
	if !rb.IsWrapping() {
		t.Error("IsWrapping() = false, want true after overwriting")
	}
	if rb.Count() != 3 {
		t.Errorf("Count() = %d, want 3", rb.Count())
	}

	// Verify oldest message was overwritten
	messages := rb.Get()
	if messages[0].Content != "second" {
		t.Errorf("First message content = %s, want 'second' (oldest should be overwritten)", messages[0].Content)
	}
}

// TestGet_EmptyBuffer tests Get on empty buffer
func TestGet_EmptyBuffer(t *testing.T) {
	rb := New(10)
	messages := rb.Get()

	if messages == nil {
		t.Fatal("Get() returned nil, want empty slice")
	}
	if len(messages) != 0 {
		t.Errorf("Get() returned %d messages, want 0", len(messages))
	}
}

// TestGet_ChronologicalOrder tests message ordering
func TestGet_ChronologicalOrder(t *testing.T) {
	rb := New(5)

	// Create messages with specific timestamps
	baseTime := time.Now()
	messages := []*Message{
		createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "first", baseTime),
		createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "second", baseTime.Add(1*time.Second)),
		createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "third", baseTime.Add(2*time.Second)),
	}

	for _, msg := range messages {
		rb.Push(msg)
	}

	retrieved := rb.Get()
	if len(retrieved) != 3 {
		t.Fatalf("Get() returned %d messages, want 3", len(retrieved))
	}

	// Verify chronological order
	for i, msg := range retrieved {
		if msg.Content != messages[i].Content {
			t.Errorf("Message[%d].Content = %s, want %s", i, msg.Content, messages[i].Content)
		}
	}
}

// TestGet_AfterWrapping tests Get with wrapped buffer
func TestGet_AfterWrapping(t *testing.T) {
	rb := New(3)

	// Fill buffer and wrap around
	baseTime := time.Now()
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "first", baseTime))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "second", baseTime.Add(1*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "third", baseTime.Add(2*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "fourth", baseTime.Add(3*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "fifth", baseTime.Add(4*time.Second)))

	messages := rb.Get()
	if len(messages) != 3 {
		t.Fatalf("Get() returned %d messages, want 3", len(messages))
	}

	// The fourth and fifth overwrote the first and second.
	expectedContents := []string{"third", "fourth", "fifth"}
	for i, msg := range messages {
		if msg.Content != expectedContents[i] {
			t.Errorf("Message[%d].Content = %s, want %s", i, msg.Content, expectedContents[i])
		}
	}
}

// TestGetSince_EmptyBuffer tests GetSince on empty buffer
func TestGetSince_EmptyBuffer(t *testing.T) {
	rb := New(10)
	messages := rb.GetSince(time.Now())

	if messages == nil {
		t.Fatal("GetSince() returned nil, want empty slice")
	}
	if len(messages) != 0 {
		t.Errorf("GetSince() returned %d messages, want 0", len(messages))
	}
}

// TestGetSince_Filtering tests timestamp filtering
func TestGetSince_Filtering(t *testing.T) {
	rb := New(10)

	baseTime := time.Now()
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "old1", baseTime.Add(-10*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "old2", baseTime.Add(-5*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "new1", baseTime.Add(1*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "new2", baseTime.Add(2*time.Second)))

	messages := rb.GetSince(baseTime)

	if len(messages) != 2 {
		t.Fatalf("GetSince() returned %d messages, want 2", len(messages))
	}

	expectedContents := []string{"new1", "new2"}
	for i, msg := range messages {
		if msg.Content != expectedContents[i] {
			t.Errorf("Message[%d].Content = %s, want %s", i, msg.Content, expectedContents[i])
		}
	}
}

// TestGetSince_AfterWrapping tests GetSince with wrapped buffer
func TestGetSince_AfterWrapping(t *testing.T) {
	rb := New(3)

	baseTime := time.Now()
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "old1", baseTime.Add(-10*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "old2", baseTime.Add(-5*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "old3", baseTime.Add(-3*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "new1", baseTime.Add(1*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "new2", baseTime.Add(2*time.Second)))

	messages := rb.GetSince(baseTime)

	if len(messages) != 2 {
		t.Fatalf("GetSince() returned %d messages, want 2", len(messages))
	}

	for _, msg := range messages {
		if !msg.Timestamp.After(baseTime) {
			t.Errorf("Message with content %s has timestamp %v, want after %v", msg.Content, msg.Timestamp, baseTime)
		}
	}
}

// TestGetSince_NoMatchingMessages tests GetSince with no matches
func TestGetSince_NoMatchingMessages(t *testing.T) {
	rb := New(5)

	baseTime := time.Now()
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "old1", baseTime.Add(-10*time.Second)))
	rb.Push(createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "old2", baseTime.Add(-5*time.Second)))

	messages := rb.GetSince(baseTime.Add(1 * time.Second))

	if len(messages) != 0 {
		t.Errorf("GetSince() returned %d messages, want 0", len(messages))
	}
}

// TestDelete_EmptyBuffer tests Delete on empty buffer
func TestDelete_EmptyBuffer(t *testing.T) {
	rb := New(10)
	deleted := rb.Delete(uuid.New(), uuid.New(), "nonexistent")

	if deleted {
		t.Error("Delete() = true, want false for empty buffer")
	}
}

// TestDelete_NonExistent tests Delete with non-existent ID
func TestDelete_NonExistent(t *testing.T) {
	rb := New(10)
	msg := createTestMessage("room1", "test")
	rb.Push(msg)

	deleted := rb.Delete(uuid.New(), msg.CreatorID, msg.Content)

	if deleted {
		t.Error("Delete() = true, want false for non-existent ID")
	}
	if rb.Count() != 1 {
		t.Errorf("Count() = %d, want 1 (message should not be deleted)", rb.Count())
	}
}

// TestDelete_WrongCreatorID tests Delete with wrong creator ID
func TestDelete_WrongCreatorID(t *testing.T) {
	rb := New(10)
	msg := createTestMessage("room1", "test")
	rb.Push(msg)

	deleted := rb.Delete(msg.ID, uuid.New(), msg.Content)

	if deleted {
		t.Error("Delete() = true, want false for wrong creator ID")
	}
	if rb.Count() != 1 {
		t.Errorf("Count() = %d, want 1 (message should not be deleted)", rb.Count())
	}
}

// TestDelete_WrongContent tests Delete with wrong content
func TestDelete_WrongContent(t *testing.T) {
	rb := New(10)
	msg := createTestMessage("room1", "test")
	rb.Push(msg)

	deleted := rb.Delete(msg.ID, msg.CreatorID, "wrong content")

	if deleted {
		t.Error("Delete() = true, want false for wrong content")
	}
	if rb.Count() != 1 {
		t.Errorf("Count() = %d, want 1 (message should not be deleted)", rb.Count())
	}
}

// TestDelete_Success tests successful deletion
func TestDelete_Success(t *testing.T) {
	rb := New(10)
	msg1 := createTestMessage("room1", "first")
	msg2 := createTestMessage("room1", "second")
	msg3 := createTestMessage("room1", "third")
	rb.Push(msg1)
	rb.Push(msg2)
	rb.Push(msg3)

	// Delete middle message
	deleted := rb.Delete(msg2.ID, msg2.CreatorID, msg2.Content)

	if !deleted {
		t.Error("Delete() = false, want true")
	}
	if rb.Count() != 2 {
		t.Errorf("Count() = %d, want 2", rb.Count())
	}

	// Verify remaining messages
	messages := rb.Get()
	if len(messages) != 2 {
		t.Fatalf("Get() returned %d messages, want 2", len(messages))
	}
	if messages[0].ID != msg1.ID || messages[1].ID != msg3.ID {
		t.Error("Remaining messages are not first and third")
	}
}

// TestDelete_FromWrappedBuffer tests deletion after wrapping
func TestDelete_FromWrappedBuffer(t *testing.T) {
	rb := New(3)

	msg1 := createTestMessage("room1", "first")
	msg2 := createTestMessage("room1", "second")
	msg3 := createTestMessage("room1", "third")
	msg4 := createTestMessage("room1", "fourth")

	rb.Push(msg1)
	rb.Push(msg2)
	rb.Push(msg3)
	rb.Push(msg4) // Overwrites msg1

	if !rb.IsWrapping() {
		t.Fatal("Buffer should be wrapping")
	}

	// Delete msg3 (oldest remaining message)
	deleted := rb.Delete(msg3.ID, msg3.CreatorID, msg3.Content)

	if !deleted {
		t.Error("Delete() = false, want true")
	}
	if rb.Count() != 2 {
		t.Errorf("Count() = %d, want 2", rb.Count())
	}

	// Verify wrapping flag reset
	if rb.IsWrapping() {
		t.Error("IsWrapping() = true, want false after deletion brings count below size")
	}
}

// TestDelete_ResetsWrappingFlag tests that wrapping flag resets appropriately
func TestDelete_ResetsWrappingFlag(t *testing.T) {
	rb := New(3)

	// Fill and wrap
	rb.Push(createTestMessage("room1", "m1"))
	rb.Push(createTestMessage("room1", "m2"))
	rb.Push(createTestMessage("room1", "m3"))
	msg4 := createTestMessage("room1", "m4")
	rb.Push(msg4)

	if !rb.IsWrapping() {
		t.Fatal("Buffer should be wrapping before deletion")
	}

	// Delete one message
	deleted := rb.Delete(msg4.ID, msg4.CreatorID, msg4.Content)
	if !deleted {
		t.Fatal("Delete() failed")
	}

	if rb.IsWrapping() {
		t.Error("IsWrapping() = true, want false after deleting from wrapped buffer")
	}
}

// TestGetByID_EmptyBuffer tests GetByID on empty buffer
func TestGetByID_EmptyBuffer(t *testing.T) {
	rb := New(10)
	msg := rb.GetByID(uuid.New())

	if msg != nil {
		t.Error("GetByID() returned non-nil, want nil for empty buffer")
	}
}

// TestGetByID_Found tests successful retrieval by ID
func TestGetByID_Found(t *testing.T) {
	rb := New(10)
	msg1 := createTestMessage("room1", "first")
	msg2 := createTestMessage("room1", "second")
	rb.Push(msg1)
	rb.Push(msg2)

	retrieved := rb.GetByID(msg2.ID)

	if retrieved == nil {
		t.Fatal("GetByID() returned nil, want message")
	}
	if retrieved.ID != msg2.ID {
		t.Errorf("GetByID() returned message with ID %v, want %v", retrieved.ID, msg2.ID)
	}
	if retrieved.Content != msg2.Content {
		t.Errorf("GetByID() returned message with content %s, want %s", retrieved.Content, msg2.Content)
	}
}

// TestGetByID_NotFound tests GetByID with non-existent ID
func TestGetByID_NotFound(t *testing.T) {
	rb := New(10)
	rb.Push(createTestMessage("room1", "test"))

	retrieved := rb.GetByID(uuid.New())

	if retrieved != nil {
		t.Error("GetByID() returned non-nil, want nil for non-existent ID")
	}
}

// TestGetByID_AfterWrapping tests GetByID with wrapped buffer
func TestGetByID_AfterWrapping(t *testing.T) {
	rb := New(3)

	msg1 := createTestMessage("room1", "first")
	msg2 := createTestMessage("room1", "second")
	msg3 := createTestMessage("room1", "third")
	msg4 := createTestMessage("room1", "fourth")

	rb.Push(msg1)
	rb.Push(msg2)
	rb.Push(msg3)
	rb.Push(msg4) // Overwrites msg1

	// msg1 should not be found (overwritten)
	retrieved := rb.GetByID(msg1.ID)
	if retrieved != nil {
		t.Error("GetByID() found overwritten message")
	}

	// msg2, msg3, msg4 should be found
	for _, msg := range []*Message{msg2, msg3, msg4} {
		retrieved := rb.GetByID(msg.ID)
		if retrieved == nil {
			t.Errorf("GetByID() returned nil for message %s", msg.Content)
		} else if retrieved.ID != msg.ID {
			t.Errorf("GetByID() returned wrong message")
		}
	}
}

// TestCount_Accuracy tests Count accuracy through operations
func TestCount_Accuracy(t *testing.T) {
	rb := New(5)

	if rb.Count() != 0 {
		t.Errorf("Initial Count() = %d, want 0", rb.Count())
	}

	// Add messages
	msg1 := createTestMessage("room1", "m1")
	rb.Push(msg1)
	if rb.Count() != 1 {
		t.Errorf("Count() after 1 push = %d, want 1", rb.Count())
	}

	rb.Push(createTestMessage("room1", "m2"))
	rb.Push(createTestMessage("room1", "m3"))
	if rb.Count() != 3 {
		t.Errorf("Count() after 3 pushes = %d, want 3", rb.Count())
	}

	// Delete a message
	rb.Delete(msg1.ID, msg1.CreatorID, msg1.Content)
	if rb.Count() != 2 {
		t.Errorf("Count() after delete = %d, want 2", rb.Count())
	}

	// Fill and wrap
	rb.Push(createTestMessage("room1", "m4"))
	rb.Push(createTestMessage("room1", "m5"))
	rb.Push(createTestMessage("room1", "m6"))
	rb.Push(createTestMessage("room1", "m7"))
	if rb.Count() != 5 {
		t.Errorf("Count() after wrapping = %d, want 5", rb.Count())
	}
}

// TestSize_Immutable tests that Size never changes
func TestSize_Immutable(t *testing.T) {
	rb := New(5)
	initialSize := rb.Size()

	rb.Push(createTestMessage("room1", "m1"))
	if rb.Size() != initialSize {
		t.Errorf("Size() changed after push")
	}

	rb.Push(createTestMessage("room1", "m2"))
	rb.Push(createTestMessage("room1", "m3"))
	rb.Push(createTestMessage("room1", "m4"))
	rb.Push(createTestMessage("room1", "m5"))
	rb.Push(createTestMessage("room1", "m6")) // Wrap
	if rb.Size() != initialSize {
		t.Errorf("Size() changed after wrapping")
	}
}

// TestIsWrapping_Transitions tests wrapping flag transitions
func TestIsWrapping_Transitions(t *testing.T) {
	rb := New(3)

	if rb.IsWrapping() {
		t.Error("IsWrapping() = true initially, want false")
	}

	rb.Push(createTestMessage("room1", "m1"))
	rb.Push(createTestMessage("room1", "m2"))
	if rb.IsWrapping() {
		t.Error("IsWrapping() = true before full, want false")
	}

	rb.Push(createTestMessage("room1", "m3"))
	if rb.IsWrapping() {
		t.Error("IsWrapping() = true when full (not overwritten yet), want false")
	}

	msg4 := createTestMessage("room1", "m4")
	rb.Push(msg4) // First overwrite
	if !rb.IsWrapping() {
		t.Error("IsWrapping() = false after overwrite, want true")
	}

	// Delete to bring count below size
	rb.Delete(msg4.ID, msg4.CreatorID, msg4.Content)
	if rb.IsWrapping() {
		t.Error("IsWrapping() = true after deletion, want false")
	}
}

// TestConcurrent_PushAndGet tests concurrent push and get operations
func TestConcurrent_PushAndGet(t *testing.T) {
	rb := New(100)
	var wg sync.WaitGroup
	pushCount := 50
	getCount := 50

	// Concurrent pushes
	for i := 0; i < pushCount; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			msg := createTestMessage("room1", "concurrent")
			rb.Push(msg)
		}(i)
	}

	// Concurrent gets
	for i := 0; i < getCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rb.Get()
		}()
	}

	wg.Wait()

	if rb.Count() != pushCount {
		t.Errorf("Count() = %d, want %d after concurrent operations", rb.Count(), pushCount)
	}
}

// TestConcurrent_PushAndDelete tests concurrent push and delete operations
func TestConcurrent_PushAndDelete(t *testing.T) {
	rb := New(100)
	var wg sync.WaitGroup

	// Push initial messages
	messages := make([]*Message, 20)
	for i := 0; i < 20; i++ {
		messages[i] = createTestMessage("room1", "test")
		rb.Push(messages[i])
	}

	// Concurrent deletes
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(msg *Message) {
			defer wg.Done()
			rb.Delete(msg.ID, msg.CreatorID, msg.Content)
		}(messages[i])
	}

	// Concurrent pushes
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg := createTestMessage("room1", "new")
			rb.Push(msg)
		}()
	}

	wg.Wait()

	if rb.Count() != 20 {
		t.Errorf("Count() = %d, want 20 after concurrent push/delete", rb.Count())
	}
}

// TestConcurrent_GetByIDAndPush tests concurrent GetByID and Push operations
func TestConcurrent_GetByIDAndPush(t *testing.T) {
	rb := New(100)
	var wg sync.WaitGroup

	// Push initial message
	targetMsg := createTestMessage("room1", "target")
	rb.Push(targetMsg)

	// Concurrent GetByID calls
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rb.GetByID(targetMsg.ID)
		}()
	}

	// Concurrent Push calls
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg := createTestMessage("room1", "concurrent")
			rb.Push(msg)
		}()
	}

	wg.Wait()

	// Verify target message still exists (buffer is large enough)
	retrieved := rb.GetByID(targetMsg.ID)
	if retrieved == nil {
		t.Error("Target message was lost during concurrent operations")
	}
}

// TestConcurrent_GetSinceAndPush tests concurrent GetSince and Push operations
func TestConcurrent_GetSinceAndPush(t *testing.T) {
	rb := New(100)
	var wg sync.WaitGroup
	timestamp := time.Now()

	// Concurrent GetSince calls
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rb.GetSince(timestamp)
		}()
	}

	// Concurrent Push calls with timestamps after threshold
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg := createTestMessageWithFields(uuid.New(), uuid.New(), "room1", "new", timestamp.Add(1*time.Second))
			rb.Push(msg)
		}()
	}

	wg.Wait()

	messages := rb.GetSince(timestamp)
	if len(messages) != 50 {
		t.Errorf("GetSince() returned %d messages, want 50", len(messages))
	}
}

// TestConcurrent_MultipleOperations tests various operations concurrently
func TestConcurrent_MultipleOperations(t *testing.T) {
	rb := New(50)
	var wg sync.WaitGroup

	// Push initial messages
	initialMessages := make([]*Message, 10)
	for i := 0; i < 10; i++ {
		initialMessages[i] = createTestMessage("room1", "initial")
		rb.Push(initialMessages[i])
	}

	operations := 100

	// Mix of operations
	for i := 0; i < operations; i++ {
		// Push
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg := createTestMessage("room1", "concurrent")
			rb.Push(msg)
		}()

		// Get
		wg.Add(1)
		go func() {
			defer wg.Done()
			rb.Get()
		}()

		// Count
		wg.Add(1)
		go func() {
			defer wg.Done()
			rb.Count()
		}()

		// IsWrapping
		wg.Add(1)
		go func() {
			defer wg.Done()
			rb.IsWrapping()
		}()
	}

	wg.Wait()

	// Verify buffer is in valid state
	count := rb.Count()
	if count < 0 || count > rb.Size() {
		t.Errorf("Count() = %d, want between 0 and %d", count, rb.Size())
	}

	messages := rb.Get()
	if len(messages) != count {
		t.Errorf("Get() returned %d messages, Count() = %d (mismatch)", len(messages), count)
	}
}

// TestWrappingBehavior_EdgeCases tests edge cases in wrapping behavior
func TestWrappingBehavior_EdgeCases(t *testing.T) {
	rb := New(2)

	msg1 := createTestMessage("room1", "first")
	msg2 := createTestMessage("room1", "second")
	msg3 := createTestMessage("room1", "third")

	rb.Push(msg1)
	rb.Push(msg2)

	// At this point: buffer full, not wrapping
	if rb.IsWrapping() {
		t.Error("IsWrapping() = true when full but not overwritten, want false")
	}

	rb.Push(msg3)

	// Now wrapping
	if !rb.IsWrapping() {
		t.Error("IsWrapping() = false after overwrite, want true")
	}

	// Verify oldest (msg1) was removed
	retrieved := rb.GetByID(msg1.ID)
	if retrieved != nil {
		t.Error("Oldest message still exists after overwrite")
	}

	// Verify msg2 and msg3 exist
	if rb.GetByID(msg2.ID) == nil {
		t.Error("Second message not found after wrap")
	}
	if rb.GetByID(msg3.ID) == nil {
		t.Error("Third message not found after wrap")
	}
}

// TestDelete_OrderPreservation tests that deletion preserves order
func TestDelete_OrderPreservation(t *testing.T) {
	rb := New(10)

	msg1 := createTestMessage("room1", "first")
	msg2 := createTestMessage("room1", "second")
	msg3 := createTestMessage("room1", "third")
	msg4 := createTestMessage("room1", "fourth")

	rb.Push(msg1)
	rb.Push(msg2)
	rb.Push(msg3)
	rb.Push(msg4)

	// Delete second message
	rb.Delete(msg2.ID, msg2.CreatorID, msg2.Content)

	messages := rb.Get()
	expectedContents := []string{"first", "third", "fourth"}

	if len(messages) != len(expectedContents) {
		t.Fatalf("Get() returned %d messages, want %d", len(messages), len(expectedContents))
	}

	for i, msg := range messages {
		if msg.Content != expectedContents[i] {
			t.Errorf("Message[%d].Content = %s, want %s", i, msg.Content, expectedContents[i])
		}
	}
}

// ============================================================================
// BENCHMARKS
// ============================================================================

// BenchmarkPush measures push performance
func BenchmarkPush(b *testing.B) {
	rb := New(10000)
	msg := createTestMessage("room1", "benchmark message")

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rb.Push(msg)
	}
}

// BenchmarkPush_Wrapping measures push performance when buffer wraps
func BenchmarkPush_Wrapping(b *testing.B) {
	rb := New(100) // Small buffer to force wrapping
	msg := createTestMessage("room1", "benchmark message")

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rb.Push(msg)
	}
}

// BenchmarkGet measures get performance
func BenchmarkGet(b *testing.B) {
	rb := New(1000)
	// Pre-populate buffer
	for i := 0; i < 1000; i++ {
		rb.Push(createTestMessage("room1", "message"))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = rb.Get()
	}
}

// BenchmarkGet_Empty measures get performance on empty buffer
func BenchmarkGet_Empty(b *testing.B) {
	rb := New(1000)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = rb.Get()
	}
}

// BenchmarkGetSince measures GetSince performance
func BenchmarkGetSince(b *testing.B) {
	rb := New(1000)
	// Pre-populate buffer
	for i := 0; i < 1000; i++ {
		rb.Push(createTestMessage("room1", "message"))
	}
	since := time.Now().Add(-1 * time.Hour)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = rb.GetSince(since)
	}
}

// BenchmarkGetByID measures GetByID performance
func BenchmarkGetByID(b *testing.B) {
	rb := New(1000)
	// Pre-populate and save IDs
	ids := make([]uuid.UUID, 1000)
	for i := 0; i < 1000; i++ {
		msg := createTestMessage("room1", "message")
		ids[i] = msg.ID
		rb.Push(msg)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = rb.GetByID(ids[i%1000])
	}
}

// BenchmarkDelete measures delete performance
func BenchmarkDelete(b *testing.B) {
	rb := New(10000)
	creatorID := uuid.New()
	// Pre-populate buffer
	for i := 0; i < 10000; i++ {
		msg := &Message{
			ID:        uuid.New(),
			CreatorID: creatorID,
			RoomID:    "room1",
			Content:   "message",
			Timestamp: time.Now(),
		}
		rb.Push(msg)
	}
	messages := rb.Get()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx := i % len(messages)
		rb.Delete(messages[idx].ID, messages[idx].CreatorID, messages[idx].Content)
	}
}

// BenchmarkConcurrentPush measures concurrent push performance
func BenchmarkConcurrentPush(b *testing.B) {
	rb := New(10000)
	msg := createTestMessage("room1", "benchmark message")

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			rb.Push(msg)
		}
	})
}

// BenchmarkConcurrentPushGet measures concurrent push and get performance
func BenchmarkConcurrentPushGet(b *testing.B) {
	rb := New(10000)
	// Pre-populate
	for i := 0; i < 1000; i++ {
		rb.Push(createTestMessage("room1", "initial"))
	}
	msg := createTestMessage("room1", "benchmark message")

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			rb.Push(msg)
			_ = rb.Get()
		}
	})
}

// BenchmarkCount measures count performance
func BenchmarkCount(b *testing.B) {
	rb := New(1000)
	for i := 0; i < 500; i++ {
		rb.Push(createTestMessage("room1", "message"))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = rb.Count()
	}
}

// Seq is the paging cursor, so it must keep counting past wrap-around: a
// position in a full buffer would repeat 1..size forever.
func TestPush_SeqIsMonotonicAcrossWrap(t *testing.T) {
	rb := New(3)
	for i := 1; i <= 7; i++ {
		msg := &Message{ID: uuid.New()}
		rb.Push(msg)
		if msg.Seq != int64(i) {
			t.Fatalf("push %d got seq %d", i, msg.Seq)
		}
	}
	got := rb.Get()
	for i, want := range []int64{5, 6, 7} {
		if got[i].Seq != want {
			t.Errorf("Get()[%d].Seq = %d, want %d", i, got[i].Seq, want)
		}
	}
}

func TestGetAfter(t *testing.T) {
	rb := New(4)
	for i := 0; i < 6; i++ { // retained: seq 3,4,5,6
		rb.Push(&Message{ID: uuid.New()})
	}
	seqs := func(ms []*Message) []int64 {
		out := []int64{}
		for _, m := range ms {
			out = append(out, m.Seq)
		}
		return out
	}
	for _, tc := range []struct {
		after int64
		limit int
		want  []int64
	}{
		{0, 0, []int64{3, 4, 5, 6}}, // fell behind: resumes at the oldest retained
		{4, 0, []int64{5, 6}},
		{3, 2, []int64{4, 5}},
		{6, 0, []int64{}}, // caught up
		{99, 0, []int64{}},
		{-1, 1, []int64{3}},
	} {
		got := seqs(rb.GetAfter(tc.after, tc.limit))
		if len(got) != len(tc.want) {
			t.Errorf("GetAfter(%d,%d) = %v, want %v", tc.after, tc.limit, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("GetAfter(%d,%d) = %v, want %v", tc.after, tc.limit, got, tc.want)
				break
			}
		}
	}

	// Unwrapped buffer too.
	small := New(10)
	small.Push(&Message{ID: uuid.New()})
	small.Push(&Message{ID: uuid.New()})
	if got := seqs(small.GetAfter(1, 0)); len(got) != 1 || got[0] != 2 {
		t.Errorf("unwrapped GetAfter(1,0) = %v, want [2]", got)
	}
}

// TestMaxBytes_DropsOldest: over the byte budget, the oldest messages go
// first, the count still caps, and seq paging skips the dropped ones.
func TestMaxBytes_DropsOldest(t *testing.T) {
	rb := New(100)
	rb.SetMaxBytes(30)
	for i := 0; i < 5; i++ {
		_, over := rb.Push(createTestMessage("r", "0123456789")) // 10 bytes
		if want := i >= 3; over != want {
			t.Errorf("push %d: overwritten = %v, want %v", i+1, over, want)
		}
	}
	if rb.Count() != 3 || rb.Bytes() != 30 {
		t.Fatalf("Count/Bytes = %d/%d, want 3/30", rb.Count(), rb.Bytes())
	}
	if got := seqsOf(rb.Get()); len(got) != 3 || got[0] != 3 || got[2] != 5 {
		t.Errorf("Get seqs = %v, want [3 4 5]", got)
	}
	if got := seqsOf(rb.GetAfter(0, 0)); len(got) != 3 || got[0] != 3 {
		t.Errorf("GetAfter(0) = %v, want [3 4 5]", got)
	}
	if got := seqsOf(rb.GetAfter(3, 1)); len(got) != 1 || got[0] != 4 {
		t.Errorf("GetAfter(3,1) = %v, want [4]", got)
	}
}

// TestMaxBytes_KeepsNewest: a message bigger than the whole budget is still
// stored, alone.
func TestMaxBytes_KeepsNewest(t *testing.T) {
	rb := New(10)
	rb.SetMaxBytes(8)
	rb.Push(createTestMessage("r", "abc"))
	big := createTestMessage("r", "0123456789abcdef")
	rb.Push(big)
	got := rb.Get()
	if len(got) != 1 || got[0].ID != big.ID || rb.Bytes() != 16 {
		t.Fatalf("Get = %d messages, Bytes = %d; want only the 16-byte one", len(got), rb.Bytes())
	}
}

// TestMaxBytes_WrapAndDelete: byte drops and count overwrites interleave on a
// small ring; delete, GetByID and GetSince still find messages, and Bytes
// stays the sum of what is held.
func TestMaxBytes_WrapAndDelete(t *testing.T) {
	rb := New(4)
	rb.SetMaxBytes(12)
	var msgs []*Message
	for _, c := range []string{"aaaa", "bb", "cccccc", "d", "eeee", "ff", "g"} {
		m := createTestMessage("r", c)
		msgs = append(msgs, m)
		rb.Push(m)
	}
	sum := func() int {
		n := 0
		for _, m := range rb.Get() {
			n += len(m.Content)
		}
		return n
	}
	if rb.Bytes() != sum() || rb.Bytes() > 12 {
		t.Fatalf("Bytes = %d, held sum = %d, budget 12", rb.Bytes(), sum())
	}
	// Newest four that fit: "d","eeee","ff","g" = 8 bytes (count cap 4).
	if got := rb.Get(); len(got) != 4 || got[0].Content != "d" || got[3].Content != "g" {
		t.Fatalf("Get = %v", contents(got))
	}
	if !rb.Delete(msgs[4].ID, msgs[4].CreatorID, "eeee") {
		t.Fatal("Delete eeee failed")
	}
	if got := contents(rb.Get()); len(got) != 3 || got[0] != "d" || got[1] != "ff" || got[2] != "g" {
		t.Fatalf("after delete Get = %v", got)
	}
	if rb.Bytes() != sum() {
		t.Errorf("Bytes = %d after delete, held sum = %d", rb.Bytes(), sum())
	}
	if rb.GetByID(msgs[6].ID) == nil || rb.GetByID(msgs[0].ID) != nil {
		t.Error("GetByID: want newest found and dropped oldest gone")
	}
	if got := rb.GetSince(time.Time{}); len(got) != 3 {
		t.Errorf("GetSince(zero) = %d messages, want 3", len(got))
	}
	m := createTestMessage("r", "hhhhhhhhhh") // 10 bytes: d and ff must go, g still fits
	rb.Push(m)
	if got := contents(rb.Get()); len(got) != 2 || got[0] != "g" || got[1] != "hhhhhhhhhh" || rb.Bytes() != 11 {
		t.Errorf("after big push Get = %v, Bytes = %d", got, rb.Bytes())
	}
}

func contents(msgs []*Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.Content
	}
	return out
}

func seqsOf(msgs []*Message) []int64 {
	out := make([]int64, len(msgs))
	for i, m := range msgs {
		out[i] = m.Seq
	}
	return out
}

func TestFootprintAndEvictOldest(t *testing.T) {
	rb := New(10)
	if rb.EvictOldest() != 0 || rb.Footprint() != 0 {
		t.Fatal("empty buffer must have nothing to evict and no footprint")
	}
	rb.Push(createTestMessage("r", "aaaa"))
	rb.Push(createTestMessage("r", "bbbbbbbb"))
	if got, want := rb.Footprint(), 12+2*MessageOverhead; got != want {
		t.Fatalf("Footprint = %d, want %d", got, want)
	}
	if freed := rb.EvictOldest(); freed != 4+MessageOverhead {
		t.Fatalf("EvictOldest freed %d, want the oldest (4 + overhead)", freed)
	}
	msgs := rb.Get()
	if len(msgs) != 1 || msgs[0].Content != "bbbbbbbb" {
		t.Fatalf("after eviction: %+v", msgs)
	}
	if rb.Bytes() != 8 || rb.Count() != 1 {
		t.Fatalf("bytes %d count %d", rb.Bytes(), rb.Count())
	}
	// Pushing after an eviction keeps order and accounting.
	rb.Push(createTestMessage("r", "cc"))
	if msgs := rb.Get(); len(msgs) != 2 || msgs[1].Content != "cc" || rb.Bytes() != 10 {
		t.Fatalf("after push: %+v bytes %d", msgs, rb.Bytes())
	}
}

// TestSlotsGrowOnDemand: a buffer allocates slots as messages arrive, not
// all of size up front, and behaves exactly as before across the point
// where it starts to wrap.
func TestSlotsGrowOnDemand(t *testing.T) {
	const size = 100
	rb := New(size)
	if cap(rb.buffer) > initialSlots {
		t.Fatalf("new buffer allocated %d slots", cap(rb.buffer))
	}
	contents := func() []string {
		var out []string
		for _, m := range rb.Get() {
			out = append(out, m.Content)
		}
		return out
	}
	for i := 0; i < 40; i++ {
		rb.Push(createTestMessage("r", fmt.Sprintf("m%03d", i)))
	}
	if cap(rb.buffer) > size || len(rb.buffer) != 40 {
		t.Fatalf("after 40: len %d cap %d", len(rb.buffer), cap(rb.buffer))
	}
	// Evictions and a delete while still growing, then keep pushing.
	rb.EvictOldest()
	rb.EvictOldest()
	victim := rb.Get()[5]
	if !rb.Delete(victim.ID, victim.CreatorID, victim.Content) {
		t.Fatal("delete failed")
	}
	for i := 40; i < 250; i++ {
		rb.Push(createTestMessage("r", fmt.Sprintf("m%03d", i)))
	}
	if cap(rb.buffer) != size || len(rb.buffer) != size {
		t.Fatalf("after wrapping: len %d cap %d, want %d", len(rb.buffer), cap(rb.buffer), size)
	}
	got := contents()
	if len(got) != size || got[0] != "m150" || got[size-1] != "m249" {
		t.Fatalf("after wrapping: %d messages, first %q last %q", len(got), got[0], got[len(got)-1])
	}
	for i := 1; i < len(got); i++ {
		if got[i] <= got[i-1] {
			t.Fatalf("out of order at %d: %q after %q", i, got[i], got[i-1])
		}
	}
}

// signedTestMessage is a message carrying an ML-DSA-65-sized signature
// (3,309 bytes) and public key (1,952 bytes).
func signedTestMessage(roomID, content string) *Message {
	m := createTestMessage(roomID, content)
	m.Signed = &Signature{
		Sender:         "heimdall",
		Signature:      make([]byte, 3309),
		PublicKey:      make([]byte, 1952),
		Algorithm:      "ML-DSA-65",
		SignedAtUnixMs: 1,
	}
	return m
}

// TestSignedMessageBytesIncludeSignature (FND-021): a signed message holds
// its signature, public key, sender and algorithm as well as its content,
// and the byte budget, Footprint and EvictOldest must all count them.
// Counting Content alone let a signed room hold ~5.3 KB per message that
// no budget saw.
func TestSignedMessageBytesIncludeSignature(t *testing.T) {
	const content = "drift"
	one := len(content) + 3309 + 1952 + len("heimdall") + len("ML-DSA-65")

	rb := New(100)
	for i := 0; i < 4; i++ {
		rb.Push(signedTestMessage("drift.west", content))
	}
	if got, want := rb.Bytes(), 4*one; got != want {
		t.Fatalf("Bytes = %d, want %d (content + signature + key + sender + algorithm)", got, want)
	}
	if got, want := rb.Footprint(), 4*(one+MessageOverhead); got != want {
		t.Fatalf("Footprint = %d, want %d", got, want)
	}
	if freed := rb.EvictOldest(); freed != one+MessageOverhead {
		t.Fatalf("EvictOldest freed %d, want %d", freed, one+MessageOverhead)
	}
	if got, want := rb.Bytes(), 3*one; got != want {
		t.Fatalf("Bytes after evict = %d, want %d", got, want)
	}

	// The per-room budget sees the signature: two signed messages do not
	// fit in a budget of 1.5 messages.
	small := New(100)
	small.SetMaxBytes(one + one/2)
	small.Push(signedTestMessage("drift.west", content))
	small.Push(signedTestMessage("drift.west", content))
	if small.Count() != 1 || small.Bytes() != one {
		t.Fatalf("budget %d: Count/Bytes = %d/%d, want 1/%d", one+one/2, small.Count(), small.Bytes(), one)
	}

	// Overwrite on wrap and Delete subtract the same amount they added.
	w := New(2)
	for i := 0; i < 3; i++ {
		w.Push(signedTestMessage("drift.west", content))
	}
	if w.Bytes() != 2*one {
		t.Fatalf("after wrap Bytes = %d, want %d", w.Bytes(), 2*one)
	}
	last := w.Get()[1]
	if !w.Delete(last.ID, last.CreatorID, last.Content) || w.Bytes() != one {
		t.Fatalf("after delete Bytes = %d, want %d", w.Bytes(), one)
	}
}

// ReadAfter says when messages above the reader's cursor were pushed out,
// by the count, the byte budget or EvictOldest; a deleted one is not such.
func TestReadAfter_SaysWhatIsGone(t *testing.T) {
	push := func(rb *RingBuffer, n int) {
		for range n {
			rb.Push(&Message{ID: uuid.New(), Content: "xxxxxxxxxx"})
		}
	}
	gone := func(rb *RingBuffer, after int64) bool { _, g := rb.ReadAfter(after, 0); return g }

	byCount := New(3)
	push(byCount, 3)
	if gone(byCount, 0) {
		t.Error("nothing was pushed out")
	}
	push(byCount, 2) // 1 and 2 go
	byBytes := New(10)
	byBytes.SetMaxBytes(30)
	push(byBytes, 5)
	evicted := New(10)
	push(evicted, 5)
	evicted.EvictOldest()
	evicted.EvictOldest()
	for name, rb := range map[string]*RingBuffer{"count": byCount, "bytes": byBytes, "evicted": evicted} {
		if !gone(rb, 1) || gone(rb, 2) {
			t.Errorf("%s: 1 and 2 are gone; ReadAfter(1) said %v, ReadAfter(2) %v", name, gone(rb, 1), gone(rb, 2))
		}
	}

	deleted := New(10)
	m := &Message{ID: uuid.New(), Content: "x"}
	deleted.Push(m)
	if !deleted.Delete(m.ID, m.CreatorID, m.Content) || gone(deleted, 0) {
		t.Error("a deleted message counts as gone")
	}
}
