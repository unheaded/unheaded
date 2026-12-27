// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	pb "unheaded/proto/unheaded/v1"
)

// Mock mode is the default and its tables are filled by callers: each once
// grew for as long as somebody named new flows.
func TestMockTablesAreBounded(t *testing.T) {
	ensureMockMode(t)
	resetSingletons(t)
	t.Cleanup(func() { resetSingletons(t) })
	ctx := context.Background()
	flows, slots, events := getFlowServer(), getWotanServer(), getAnamnesisServer()
	state := make([]byte, 32)
	for i := range uint32(maxMockRows) {
		if _, err := flows.Inject(ctx, &pb.InjectRequest{FlowLabel: i}); err != nil {
			t.Fatal(err)
		}
		if _, err := slots.Write(ctx, &pb.WriteRequest{FlowLabel: i, StateData: state}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := flows.Inject(ctx, &pb.InjectRequest{FlowLabel: maxMockRows}); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("a flow past the limit: %v", err)
	}
	if _, err := slots.Write(ctx, &pb.WriteRequest{FlowLabel: maxMockRows, StateData: state}); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("a slot past the limit: %v", err)
	}
	// What is there can still be used.
	if _, err := flows.Inject(ctx, &pb.InjectRequest{FlowLabel: 1}); err != nil {
		t.Error(err)
	}
	if _, err := slots.Write(ctx, &pb.WriteRequest{FlowLabel: 1, StateData: state}); err != nil {
		t.Error(err)
	}
	if n := events.GetEventCount(); n != maxMockRows {
		t.Errorf("%d events held, want %d", n, maxMockRows)
	}
}

// An answer is encoded after the handler gave up its lock: it must not be
// the row that the next Inject changes. The race detector is the judge.
func TestFlowAnswersAreCopies(t *testing.T) {
	ensureMockMode(t)
	resetSingletons(t)
	t.Cleanup(func() { resetSingletons(t) })
	ctx := context.Background()
	s := getFlowServer()
	if _, err := s.Inject(ctx, &pb.InjectRequest{FlowLabel: 7}); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	one, err := s.GetState(ctx, &pb.ReadRequest{FlowLabel: 7})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := s.Inject(ctx, &pb.InjectRequest{FlowLabel: 7, SophiaDictId: 3}); err != nil {
			t.Error(err)
		}
	})
	for _, m := range []proto.Message{list, one} {
		if _, err := proto.Marshal(m); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	if list.Flows[0].SophiaDictId != 0 || one.SophiaDictId != 0 {
		t.Error("an answer changed after it was given")
	}
}

// Pages of one listing must share one order.
func TestMockDictionaryPagesAreOrdered(t *testing.T) {
	s := &sophiaServer{mockDictionaries: map[uint32]*pb.Dictionary{}}
	for i := range uint32(20) {
		s.mockDictionaries[i] = &pb.Dictionary{Id: i}
	}
	for i := range int32(20) {
		page, err := s.listMock(&pb.DictionaryListRequest{Offset: i, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if got := page.Dictionaries[0].Id; got != uint32(i) {
			t.Fatalf("page %d holds dictionary %d", i, got)
		}
	}
}
