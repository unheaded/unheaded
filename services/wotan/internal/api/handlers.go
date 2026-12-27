// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package api is Wotan's HTTP API: rooms, members, messages and topics, with
// the per-topic configuration and publish/subscribe permissions it enforces.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
	"unheaded/pkg/wotanerr"
	"unheaded/services/wotan/internal/member"
	"unheaded/services/wotan/internal/metrics"
	"unheaded/services/wotan/internal/room"
	"unheaded/services/wotan/internal/store"
	"unheaded/services/wotan/internal/topicpattern"
	"unheaded/services/wotan/internal/wotan"
)

// Server holds the API dependencies
type Server struct {
	RoomManager            *room.Manager
	MemberManager          *member.Manager
	Wotan                  *wotan.Wotan
	PendingApprovalTimeout time.Duration
	AdminAPIKey            string // API key for admin endpoints

	// Persistent store (optional — nil means memory-only)
	Store store.MessageStore

	TopicConfig *TopicConfig // Auto-approval allowlist for topic subscribers

	// RequireIdentity: AUTH_ENABLED=true. Every topic request must carry
	// the identity auth.NewServiceHandler verified; one that reaches the
	// handlers without it (an embedding without the middleware) is 401,
	// never approved by display name.
	RequireIdentity bool
}

// NewServer creates a new API server
func NewServer(roomMgr *room.Manager, memberMgr *member.Manager, msgWotan *wotan.Wotan, pendingApprovalTimeout time.Duration) *Server {
	return &Server{
		RoomManager:            roomMgr,
		MemberManager:          memberMgr,
		Wotan:                  msgWotan,
		PendingApprovalTimeout: pendingApprovalTimeout,
		AdminAPIKey:            "", // Must be set via SetAdminAPIKey
	}
}

// SetAdminAPIKey sets the admin API key for protected endpoints
func (s *Server) SetAdminAPIKey(key string) {
	s.AdminAPIKey = key
}

type JoinRoomRequest struct {
	RoomID    string `json:"room_id"`
	Name      string `json:"name"`
	PublicKey string `json:"public_key,omitempty"`
}

type JoinRoomResponse struct {
	MemberID uuid.UUID     `json:"member_id"`
	Status   member.Status `json:"status"`
	Message  string        `json:"message"`
}

type SendMessageRequest struct {
	MemberID uuid.UUID `json:"member_id"`
	RoomID   string    `json:"room_id"`
	Content  string    `json:"content"`
}

type SendMessageResponse struct {
	MessageID   uuid.UUID `json:"message_id"`
	Timestamp   time.Time `json:"timestamp"`
	Overwritten bool      `json:"overwritten"`
}

type DeleteMessageRequest struct {
	MemberID  uuid.UUID `json:"member_id"`
	MessageID uuid.UUID `json:"message_id"`
	RoomID    string    `json:"room_id"`
	Content   string    `json:"content"`
}

type DeleteMessageResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

type GetMessagesResponse struct {
	Messages []MessageResponse `json:"messages"`
	Count    int               `json:"count"`
}

type MessageResponse struct {
	ID        uuid.UUID `json:"id"`
	CreatorID uuid.UUID `json:"creator_id"`
	Content   string    `json:"content"`
	Timestamp time.Time `json:"timestamp"`
}

// Handlers

// JoinRoom handles member join requests (creates pending member)
func (s *Server) JoinRoom(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req JoinRoomRequest
	// SECURITY: Enforce body size limit to prevent denial-of-service
	if err := json.NewDecoder(io.LimitReader(r.Body, httputil.DefaultMaxBodySize)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.RoomID == "" || req.Name == "" {
		writeError(w, http.StatusBadRequest, "room_id and name are required")
		return
	}
	if !topicpattern.ValidTopic(req.RoomID) {
		writeError(w, http.StatusBadRequest, "invalid room_id")
		return
	}
	// With auth on a member acts only as its identity (memberIsCaller), so a
	// member under any other name could never use what it was approved for.
	if id := auth.IdentityFromContext(r.Context()); id != nil && req.Name != id.Subject {
		writeError(w, http.StatusForbidden, "name must be the caller's identity")
		return
	}

	// Create pending member with timeout. Its room comes with its approval.
	newMember, err := s.MemberManager.RequestJoin(req.RoomID, req.Name, req.PublicKey, s.PendingApprovalTimeout)
	if err != nil {
		writeError(w, joinErrStatus(err), err.Error())
		return
	}

	resp := JoinRoomResponse{
		MemberID: newMember.ID,
		Status:   newMember.Status,
		Message:  "join request submitted, awaiting admin approval",
	}

	writeJSON(w, http.StatusCreated, resp)
}

// roomPermitted holds the room routes to topics.permissions (FND-043), as the
// topic routes are: a topic's room is its name, and an approved member of one
// room may name any other here. It answers a refusal itself.
func (s *Server) roomPermitted(w http.ResponseWriter, r *http.Request, action, room string) bool {
	ok, reason := s.TopicConfig.Permit(auth.IdentityFromContext(r.Context()), action, room)
	if !ok {
		log.Warn().Str("room", room).Str("caller", callerName(r)).Str("action", action).Str("reason", reason).Msg("room_access_not_permitted")
		writeCodedError(w, http.StatusForbidden, wotanerr.TopicAccessDenied, "this identity may not "+action+" there")
	}
	return ok
}

// SendMessage handles sending a message to a room
func (s *Server) SendMessage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req SendMessageRequest
	// SECURITY: Enforce body size limit to prevent denial-of-service
	if err := json.NewDecoder(io.LimitReader(r.Body, httputil.DefaultMaxBodySize)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.Content == "" || req.RoomID == "" {
		writeError(w, http.StatusBadRequest, "content and room_id are required")
		return
	}

	// Check if member is approved
	if !s.MemberManager.IsApproved(req.MemberID) {
		writeError(w, http.StatusForbidden, "member not approved or not found")
		return
	}
	// A member id is no secret (every message carries its creator's): with
	// auth on, a caller acts only through its own members.
	if !s.memberIsCaller(r, req.MemberID) {
		writeError(w, http.StatusForbidden, "member belongs to another identity")
		return
	}

	// A topic's room is its name: this path must not reach config.* rooms,
	// which only take signed messages over gRPC.
	if s.TopicConfig.RequiresSignature(req.RoomID) {
		writeCodedError(w, http.StatusForbidden, wotanerr.SignatureRequired, "signed topics (config.*, drift.*) are published over gRPC with an ML-DSA signature")
		return
	}

	if !s.roomPermitted(w, r, PermitPublish, req.RoomID) {
		return
	}

	// Get room
	rm, err := s.RoomManager.Get(req.RoomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "room not found")
		return
	}

	// Send message
	msg, overwritten := rm.SendVerifiedMessage(req.MemberID, verifiedSender(r), req.Content, nil)
	if m := metrics.Get(); m != nil {
		m.RecordMessageCreated(req.RoomID, overwritten)
	}

	// Broadcast to subscribers
	if s.Wotan != nil {
		s.Wotan.PublishMessageCreated(msg)
	}

	resp := SendMessageResponse{
		MessageID:   msg.ID,
		Timestamp:   msg.Timestamp,
		Overwritten: overwritten,
	}

	writeJSON(w, http.StatusCreated, resp)
}

// DeleteMessage handles message deletion (with triple verification)
func (s *Server) DeleteMessage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req DeleteMessageRequest
	// SECURITY: Enforce body size limit to prevent denial-of-service
	if err := json.NewDecoder(io.LimitReader(r.Body, httputil.DefaultMaxBodySize)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.Content == "" || req.RoomID == "" {
		writeError(w, http.StatusBadRequest, "message_id, content, and room_id are required")
		return
	}
	// Signed config.* messages are not deletable over HTTP: the triple
	// check uses fields any reader of the room can see.
	if s.TopicConfig.RequiresSignature(req.RoomID) {
		writeCodedError(w, http.StatusForbidden, wotanerr.SignatureRequired, "signed topic messages (config.*, drift.*) cannot be deleted over HTTP")
		return
	}

	// Check if member is approved
	if !s.MemberManager.IsApproved(req.MemberID) {
		writeError(w, http.StatusForbidden, "member not approved or not found")
		return
	}
	// A member id is no secret (every message carries its creator's): with
	// auth on, a caller acts only through its own members.
	if !s.memberIsCaller(r, req.MemberID) {
		writeError(w, http.StatusForbidden, "member belongs to another identity")
		return
	}

	if !s.roomPermitted(w, r, PermitPublish, req.RoomID) {
		return
	}

	// Get room
	rm, err := s.RoomManager.Get(req.RoomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "room not found")
		return
	}

	// Delete message (triple verification: creator + content + UUID)
	success := rm.DeleteMessage(req.MessageID, req.MemberID, req.Content)

	if !success {
		resp := DeleteMessageResponse{
			Success: false,
			Message: "message not found or verification failed",
		}
		writeJSON(w, http.StatusNotFound, resp)
		return
	}

	// Broadcast deletion to subscribers
	if s.Wotan != nil {
		s.Wotan.PublishMessageDeleted(req.RoomID, req.MessageID)
	}

	resp := DeleteMessageResponse{
		Success: true,
		Message: "message deleted successfully",
	}

	writeJSON(w, http.StatusOK, resp)
}

// GetMessages retrieves messages from a room
func (s *Server) GetMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	roomID := r.URL.Query().Get("room_id")
	memberIDStr := r.URL.Query().Get("member_id")

	if roomID == "" || memberIDStr == "" {
		writeError(w, http.StatusBadRequest, "room_id and member_id are required")
		return
	}

	memberID, err := uuid.Parse(memberIDStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid member_id")
		return
	}

	// Check if member is approved
	if !s.MemberManager.IsApproved(memberID) {
		writeError(w, http.StatusForbidden, "member not approved or not found")
		return
	}

	// A member id is no secret (every message carries its creator's): with
	// auth on, a caller acts only through its own members.
	if !s.memberIsCaller(r, memberID) {
		writeError(w, http.StatusForbidden, "member belongs to another identity")
		return
	}

	if !s.roomPermitted(w, r, PermitSubscribe, roomID) {
		return
	}

	// Get room
	rm, err := s.RoomManager.Get(roomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "room not found")
		return
	}

	// Get messages
	messages := rm.GetMessages()

	resp := GetMessagesResponse{
		Messages: make([]MessageResponse, len(messages)),
		Count:    len(messages),
	}

	for i, msg := range messages {
		resp.Messages[i] = MessageResponse{
			ID:        msg.ID,
			CreatorID: msg.CreatorID,
			Content:   msg.Content,
			Timestamp: msg.Timestamp,
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

// GetPendingMembers retrieves all pending member requests (admin only)
func (s *Server) GetPendingMembers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Admin authentication
	if err := s.requireAdminAuth(r); err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	pending := s.MemberManager.GetAllPending()
	writeJSON(w, http.StatusOK, pending)
}

// approvedRoomCreator is who a room made by an approval counts against: the
// member it is for, whose name is its verified subject with auth on.
func approvedRoomCreator(r *http.Request, mbr *member.Member) string {
	if auth.IdentityFromContext(r.Context()) == nil {
		return ""
	}
	return mbr.Name
}

// ApproveMember approves a pending member (admin only)
func (s *Server) ApproveMember(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Admin authentication
	if err := s.requireAdminAuth(r); err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req struct {
		MemberID   string `json:"member_id"`
		ApprovedBy string `json:"approved_by"`
	}

	// SECURITY: Enforce body size limit to prevent denial-of-service
	if err := json.NewDecoder(io.LimitReader(r.Body, httputil.DefaultMaxBodySize)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	memberID, err := uuid.Parse(req.MemberID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid member_id")
		return
	}

	mbr, err := s.MemberManager.Get(memberID)
	if err != nil {
		writeError(w, memberErrStatus(err), err.Error())
		return
	}
	if err := s.ensureRoom(approvedRoomCreator(r, mbr), mbr.RoomID); err != nil {
		writeError(w, roomErrStatus(err), err.Error())
		return
	}
	if err := s.MemberManager.Approve(memberID, req.ApprovedBy); err != nil {
		writeError(w, memberErrStatus(err), err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "approved"})
}

// DenyMember denies a pending member (admin only)
func (s *Server) DenyMember(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Admin authentication
	if err := s.requireAdminAuth(r); err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req struct {
		MemberID string `json:"member_id"`
	}

	// SECURITY: Enforce body size limit to prevent denial-of-service
	if err := json.NewDecoder(io.LimitReader(r.Body, httputil.DefaultMaxBodySize)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	memberID, err := uuid.Parse(req.MemberID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid member_id")
		return
	}

	if err := s.MemberManager.Deny(memberID); err != nil {
		writeError(w, memberErrStatus(err), err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "denied"})
}

// ApproveAllMembers approves all pending members (admin only)
func (s *Server) ApproveAllMembers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Admin authentication
	if err := s.requireAdminAuth(r); err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req struct {
		ApprovedBy string `json:"approved_by"`
	}

	// Body is optional, default to "admin" if not provided
	approvedBy := "admin"
	if r.Body != nil {
		// SECURITY: Enforce body size limit to prevent denial-of-service
		_ = json.NewDecoder(io.LimitReader(r.Body, httputil.DefaultMaxBodySize)).Decode(&req)
		if req.ApprovedBy != "" {
			approvedBy = req.ApprovedBy
		}
	}

	// As in ApproveMember: no room, no approval. Whoever arrives after this
	// listing stays pending for the next call.
	count, leftPending := 0, 0
	for _, mbr := range s.MemberManager.GetAllPending() {
		if err := s.ensureRoom(approvedRoomCreator(r, mbr), mbr.RoomID); err != nil {
			log.Warn().Err(err).Str("room", mbr.RoomID).Msg("approve_all_room_refused")
			leftPending++
			continue
		}
		if err := s.MemberManager.Approve(mbr.ID, approvedBy); err != nil {
			continue // denied or expired since the listing
		}
		count++
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":         "approved",
		"approved_count": count,
		"left_pending":   leftPending,
		"message":        fmt.Sprintf("approved %d pending member(s)", count),
	})
}

// Health check endpoint — standard Kingdom format
func (s *Server) Health(w http.ResponseWriter, r *http.Request) {
	health := map[string]interface{}{
		"service":       "wotan",
		"status":        "healthy",
		"version":       "0.1.0",
		"timestamp":     time.Now().UTC(),
		"rooms":         s.RoomManager.Count(),
		"total_members": s.MemberManager.Count(),
	}
	writeJSON(w, http.StatusOK, health)
}

// Helper functions

// joinErrStatus answers a refused member: too long is the request's fault, a
// full Wotan is not.
func joinErrStatus(err error) int {
	if errors.Is(err, member.ErrTooLong) {
		return http.StatusBadRequest
	}
	return http.StatusServiceUnavailable
}

// memberErrStatus maps an Approve/Deny error to its status. Every error was
// 400 before, so an unknown member read as a malformed request.
func memberErrStatus(err error) int {
	switch {
	case errors.Is(err, member.ErrMemberNotFound):
		return http.StatusNotFound
	case errors.Is(err, member.ErrInvalidStatus):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	httputil.WriteJSON(w, status, data)
}

func writeError(w http.ResponseWriter, status int, message string) {
	httputil.WriteError(w, status, http.StatusText(status), message)
}

// writeCodedError is writeError plus the wotan-memory-03 structured code in
// X-Wotan-Error (S-TRUE-WIRE Step 145). The code names the subsystem and
// the reason only; the message stays as it was for existing clients.
func writeCodedError(w http.ResponseWriter, status int, code wotanerr.Code, message string) {
	wotanerr.SetHeader(w.Header(), code)
	writeError(w, status, message)
}

// requireAdminAuth validates admin authentication for protected endpoints
// Returns nil if authentication succeeds, error otherwise
func (s *Server) requireAdminAuth(r *http.Request) error {
	// Check if admin API key is configured
	if s.AdminAPIKey == "" {
		log.Warn().Msg("admin_auth_not_configured")
		return fmt.Errorf("admin authentication not configured")
	}

	// Check X-Admin-API-Key header
	providedKey := r.Header.Get("X-Admin-API-Key")

	// Also check Authorization header with Bearer token
	if providedKey == "" {
		authHeader := r.Header.Get("Authorization")
		if len(authHeader) > 7 && authHeader[:7] == "Bearer " {
			providedKey = authHeader[7:]
		}
	}

	// Validate presence
	if providedKey == "" {
		log.Warn().
			Str("path", r.URL.Path).
			Str("remote_addr", r.RemoteAddr).
			Msg("admin_auth_missing_key")
		return fmt.Errorf("admin API key required")
	}

	// Constant-time comparison to prevent timing attacks
	if !secureCompare(providedKey, s.AdminAPIKey) {
		log.Warn().
			Str("path", r.URL.Path).
			Str("remote_addr", r.RemoteAddr).
			Msg("admin_auth_invalid_key")
		return fmt.Errorf("invalid admin API key")
	}

	log.Info().
		Str("path", r.URL.Path).
		Str("remote_addr", r.RemoteAddr).
		Msg("admin_auth_success")

	return nil
}

// secureCompare performs constant-time string comparison to prevent timing attacks
func secureCompare(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var result byte
	for i := 0; i < len(a); i++ {
		result |= a[i] ^ b[i]
	}
	return result == 0
}
