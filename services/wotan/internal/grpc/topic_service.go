// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package grpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	grpclib "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"unheaded/pkg/auth"
	"unheaded/pkg/wotanerr"
	"unheaded/services/wotan/internal/logger"
	"unheaded/services/wotan/internal/member"
	"unheaded/services/wotan/internal/metrics"
	"unheaded/services/wotan/internal/ringbuffer"
	"unheaded/services/wotan/internal/room"
	"unheaded/services/wotan/internal/signing"
	"unheaded/services/wotan/internal/store"
	"unheaded/services/wotan/internal/topicpattern"
	"unheaded/services/wotan/internal/wotan"
	chatpb "unheaded/services/wotan/proto"
	"unicode/utf8"
)

// TopicStreamsLabel is the room_id label under which open topic streams
// count in wotan_streams_active and wotan_streams_total. The pattern is
// chosen by the client, so it is not used as a label value (unbounded
// cardinality); room streams keep their room ID.
const TopicStreamsLabel = "_topic_streams"

// TopicService implements the TopicStream gRPC service for topic-based pub/sub.
// This is the gRPC equivalent of the HTTP topic handlers in api/topics.go.
// It uses the same underlying wotan.Wotan engine, room.Manager, and member.Manager.
type TopicService struct {
	chatpb.UnimplementedTopicStreamServer
	roomManager   *room.Manager
	memberManager *member.Manager
	wotan         *wotan.Wotan

	// NodeID identifies this Wotan instance in cluster mode
	NodeID string

	// Track active streams for metrics/TopicPing
	activeStreams atomic.Int64

	// Signing policy: which topic prefixes take only ML-DSA signed
	// messages and which keys are trusted for each (ADR-043 #2, ADR-105).
	// Nil still refuses unsigned config.*/drift.* and verifies nothing.
	policy *signing.Policy

	// AutoApprove gates anonymous publishers the same way the HTTP path gates
	// subscribers (configs/wotan.yaml -> topics.auto_approve). Nil means "no
	// allowlist configured", which is treated as approve-all so that embedding
	// callers and tests keep working; cmd/wotan always wires it.
	AutoApprove AutoApprover

	// Permissions gates every stream and publish by the caller's identity
	// (FND-043). nil: no per-identity limit, as before the finding.
	Permissions Permitter

	// RequireIdentity: AUTH_ENABLED=true. Every call must carry the
	// identity AuthServerOptions verified; one without it (an embedding
	// without the interceptors) is Unauthenticated, never approved by
	// display name.
	RequireIdentity bool

	// Store is the persistent message store the HTTP publish path also
	// writes to (nil: memory-only, as in tests). Without it, gRPC-only
	// publishers (signed config.* and drift.*) lived only in the ring buffer
	// and were gone after a restart. A signed message is stored with its
	// signature (FND-020).
	Store store.MessageStore
}

// MaxMessageBytes is the most one gRPC message carries, in or out
// (cmd/wotan sets both server limits from it; it is grpc-go's client default).
const MaxMessageBytes = 4 << 20

// eventOverhead is room for what a TopicEvent adds to the publish it came
// from: ids, seq, times, the node and the verified sender.
const eventOverhead = 2048

// persistTimeout bounds one background store write for a published
// message (the HTTP path uses the same bound).
const persistTimeout = 10 * time.Second

// signedPersistWait is how long a signed publish waits for that write. It is
// under the 5 s its publishers give the call: past those, the publisher
// would send again what has been taken.
const signedPersistWait = 2 * time.Second

// defaultPublisherDisplayName matches the HTTP path's default for a caller
// that supplies no name (services/wotan/internal/api/topics.go).
const defaultPublisherDisplayName = "service"

// AutoApprover reports whether a caller is on Wotan's auto-approve
// allowlist. *api.TopicConfig satisfies it; declaring the interface here
// keeps internal/grpc from importing internal/api.
//
// identity is the caller auth verified (nil with auth off): when set, its
// subject decides and displayName, which is self-reported, is a label
// only (ADR-103 §6).
type AutoApprover interface {
	IsAutoApproved(identity *auth.Identity, displayName string) bool
}

// Permitter decides per-identity topic access (FND-043): action is
// "subscribe" or "publish", pattern a topic or, for subscribe, a pattern.
// The reason is for the log, never sent to the client. api.TopicConfig
// implements it from topics.permissions; nil means not configured.
type Permitter interface {
	Permit(identity *auth.Identity, action, pattern string) (allowed bool, reason string)
}

// callerIdentity returns the verified caller, or an Unauthenticated error
// when the service requires one and the call has none.
func (s *TopicService) callerIdentity(ctx context.Context) (*auth.Identity, error) {
	id := auth.IdentityFromContext(ctx)
	if id == nil && s.RequireIdentity {
		return nil, status.Error(codes.Unauthenticated, "unauthenticated")
	}
	return id, nil
}

// NewTopicService creates a new TopicService. signingKeys are the ML-DSA
// public keys trusted to sign config.* messages; with none, every config.*
// publish is refused. drift.* trusts no key until SetSigningPolicy names
// some, so every drift.* publish is refused.
func NewTopicService(
	roomManager *room.Manager,
	memberManager *member.Manager,
	msgWotan *wotan.Wotan,
	signingKeys ...[]byte,
) *TopicService {
	policy, _ := signing.NewPolicy(signingKeys) // cannot fail without configured prefixes; a nil policy fails closed anyway
	return &TopicService{
		roomManager:   roomManager,
		memberManager: memberManager,
		wotan:         msgWotan,
		policy:        policy,
	}
}

// SetSigningPolicy replaces the signing policy (built from configs/wotan.yaml
// topics.signing_keys and topics.signed_prefixes). Call it before serving.
func (s *TopicService) SetSigningPolicy(p *signing.Policy) {
	s.policy = p
}

// messageEvent is the TopicEvent for a stored message. A signed message
// carries its signature, key, algorithm and signing time, and its sender_id
// is the sender the signature covers, so a subscriber can re-verify it with
// wotansig.VerifyEvent (ADR-105). Before, the signature was checked and
// dropped: no subscriber ever received one.
func (s *TopicService) messageEvent(topic string, msg *ringbuffer.Message, createdAt time.Time, typ chatpb.TopicEventType) *chatpb.TopicEvent {
	ev := &chatpb.TopicEvent{
		Topic:          topic,
		MessageId:      msg.ID.String(),
		SenderId:       msg.CreatorID.String(),
		Payload:        []byte(msg.Content),
		CreatedAt:      timestamppb.New(createdAt),
		Seq:            msg.Seq,
		Type:           typ,
		NodeId:         s.NodeID,
		VerifiedSender: msg.VerifiedSender,
	}
	if sg := msg.Signed; sg != nil && typ == chatpb.TopicEventType_TOPIC_MESSAGE_PUBLISHED {
		ev.SenderId = sg.Sender
		ev.Signature = sg.Signature
		ev.PublicKey = sg.PublicKey
		ev.Algorithm = sg.Algorithm
		ev.SignedAtUnixMs = sg.SignedAtUnixMs
	}
	return ev
}

// StreamTopics implements the gRPC StreamTopics method for topic-based streaming.
// Subscribes to topics matching the pattern and streams published messages.
func (s *TopicService) StreamTopics(
	req *chatpb.TopicStreamRequest,
	stream chatpb.TopicStream_StreamTopicsServer,
) error {
	ctx := stream.Context()

	// Validate request
	if req.TopicPattern == "" {
		logger.FromContext(ctx).Warn().Msg("topic_pattern_required")
		return status.Error(codes.InvalidArgument, "topic_pattern is required")
	}
	if !topicpattern.ValidPattern(req.TopicPattern) {
		logger.FromContext(ctx).Warn().Msg("topic_pattern_invalid")
		return status.Error(codes.InvalidArgument, "invalid topic_pattern")
	}

	identity, err := s.callerIdentity(ctx)
	if err != nil {
		return err
	}

	// Set default display name. With auth on the member is the verified
	// subject; the display name is a label.
	displayName := req.DisplayName
	if displayName == "" {
		displayName = "grpc-subscriber"
	}
	memberName := displayName
	if identity != nil {
		memberName = identity.Subject
	}
	if s.Permissions != nil {
		if ok, reason := s.Permissions.Permit(identity, "subscribe", req.TopicPattern); !ok {
			logger.FromContext(ctx).Warn().
				Str("topic_pattern", req.TopicPattern).
				Str("member", memberName).
				Str("reason", reason).
				Msg("topic_stream_not_permitted")
			return codedError(ctx, codes.PermissionDenied, wotanerr.TopicAccessDenied, "this identity may not subscribe to that pattern")
		}
	}

	// Create a temporary topic for the subscription (use a pattern-based name)
	// This allows multiple subscriptions to the same pattern
	subscriptionTopic := fmt.Sprintf("_topic_pattern_%s_%s", req.TopicPattern, uuid.New().String())

	// Auto-create and approve subscriber member
	newMember, err := s.memberManager.RequestJoin(subscriptionTopic, memberName, "", 24*time.Hour)
	if err != nil {
		logger.FromContext(ctx).Warn().Err(err).Str("topic_pattern", req.TopicPattern).Msg("subscriber_refused")
		code := codes.ResourceExhausted
		if errors.Is(err, member.ErrTooLong) {
			code = codes.InvalidArgument
		}
		return status.Error(code, err.Error())
	}
	if err := s.memberManager.Approve(newMember.ID, "topic-auto-approve"); err != nil {
		logger.FromContext(ctx).Error().
			Err(err).
			Str("topic_pattern", req.TopicPattern).
			Msg("failed_to_approve_topic_subscriber")
		return status.Error(codes.Internal, "failed to create subscriber")
	}

	memberID := newMember.ID
	// The member exists for this stream only (its room name is unique to it):
	// without this, every reconnect left one behind for good.
	defer s.memberManager.Remove(memberID)

	logger.FromContext(ctx).Info().
		Str("member_id", memberID.String()).
		Str("topic_pattern", req.TopicPattern).
		Str("member", memberName).
		Str("display_name", displayName).
		Msg("topic_stream_started")

	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)
	// wotan_streams_active counted only room streams; every service streams
	// topics, so it read 0 with the kingdom subscribed.
	metrics.StreamsActive.WithLabelValues(TopicStreamsLabel).Inc()
	defer metrics.StreamsActive.WithLabelValues(TopicStreamsLabel).Dec()
	metrics.StreamsTotal.WithLabelValues(TopicStreamsLabel).Inc()

	// Replay what is held above the client's cursor (since_seq < 0: nothing).
	// Until the client is nearly level no subscription is open: a live event
	// waits in a buffer of streamBuffer, which a long replay would overrun.
	since := req.SinceSeq
	loss := &lossCount{pattern: req.TopicPattern, member: memberName}
	for _, topicName := range s.matchingTopics(req.TopicPattern) {
		loss.watch(topicName)
	}
	if since >= 0 {
		for {
			upper := s.roomManager.LastSeq()
			// Seqs are global across topics and in memory. A cursor above the
			// newest seq this process has assigned is from before a restart:
			// replay what is held, or messages published between the restart
			// and the reconnect are lost.
			if since > upper {
				since = 0
			}
			sent, err := s.replay(ctx, stream, s.matchingTopics(req.TopicPattern), since, upper, loss)
			if err != nil {
				return err
			}
			since = upper
			if sent <= replayNearlyLevel {
				break
			}
		}
	}

	// Every message from here on has a higher seq. A topic found later
	// replays its messages above this, which came before it was joined.
	startSeq := s.roomManager.LastSeq()
	matchingTopics := s.matchingTopics(req.TopicPattern)

	// One buffer for every topic, so that events go out in the order they
	// were published and a full buffer cuts all topics at the same place.
	// It starts on the stream's own room, which nobody publishes to.
	sub := s.wotan.Subscribe(subscriptionTopic, memberID, streamBuffer)
	defer s.wotan.Unsubscribe(sub)
	live := liveStream{TopicService: s, stream: stream, sub: sub, loss: loss, pattern: req.TopicPattern, startSeq: startSeq, through: make(map[string]int64)}
	for _, topicName := range matchingTopics {
		s.wotan.Join(sub, topicName)
	}

	// What came between the replay above and the subscription. Such a
	// message is in the ring and in the subscription: the live part skips it.
	live.from = s.roomManager.LastSeq()
	var through int64
	if since >= 0 {
		through = live.from
		if _, err := s.replay(ctx, stream, matchingTopics, since, through, loss); err != nil {
			return err
		}
	}
	for _, topicName := range matchingTopics {
		live.through[topicName] = through
	}

	err = live.run(ctx)
	switch status.Code(err) {
	case codes.Canceled:
		logger.FromContext(ctx).Info().
			Str("member_id", memberID.String()).
			Str("topic_pattern", req.TopicPattern).
			Msg("stream_closed_by_client")
	case codes.Unavailable:
		logger.FromContext(ctx).Warn().
			Str("member_id", memberID.String()).
			Str("topic_pattern", req.TopicPattern).
			Str("member", memberName).
			Str("reason", status.Convert(err).Message()).
			Msg("stream_closed_by_server")
	}
	return err
}

// streamBuffer is how many live events wait for one topic stream's client,
// over all its topics. The event that finds it full ends the stream.
const streamBuffer = 256

// errReaderTooSlow ends the stream of a client whose buffer is full. The
// clients of pkg/wotan-client take Unavailable as "connect again after the
// backoff and replay from the cursor", which gives them what they missed for
// as long as the rooms hold it; what they no longer hold is counted then
// (replay). It was dropped here instead, and the client's cursor moved past
// it with the next event, so no reconnect fetched it.
var errReaderTooSlow = status.Error(codes.Unavailable, "reader too slow: reconnect and replay from the last seq received")

// liveStream is the live part of one StreamTopics call.
type liveStream struct {
	*TopicService
	stream   chatpb.TopicStream_StreamTopicsServer
	sub      *wotan.Subscription
	loss     *lossCount
	pattern  string
	startSeq int64            // a topic found later is replayed from here
	from     int64            // what a joined topic has at or below it is not the live part's to send
	through  map[string]int64 // topics joined -> replayed through this seq

	top  int64             // highest seq sent
	sent [sentWindow]int64 // the seqs sent among the last sentWindow, each at seq % sentWindow
}

// sentWindow is how far a message may arrive behind a later one and still be
// told apart from those already sent. A message is numbered and published in
// two steps, so with several publishers one can overtake another.
const sentWindow = 1024

func (l *liveStream) run(ctx context.Context) error {
	discover := time.NewTicker(1 * time.Second)
	defer discover.Stop()
	for {
		select {
		case <-ctx.Done():
			return status.Error(codes.Canceled, "client disconnected")

		case event, ok := <-l.sub.Channel:
			if !ok {
				return status.Error(codes.Unavailable, "stream closed by server")
			}
			if err := l.forward(ctx, event); err != nil {
				return err
			}

		case <-l.sub.Full:
			// Nothing enters the buffer any more. What it holds came before
			// the event that did not fit.
			for len(l.sub.Channel) > 0 {
				if err := l.forward(ctx, <-l.sub.Channel); err != nil {
					return err
				}
			}
			if err := l.sendOvertaken(ctx); err != nil {
				return err
			}
			return errReaderTooSlow

		case <-discover.C:
			if err := l.joinNewTopics(ctx, false); err != nil {
				return err
			}
		}
	}
}

// forward sends one event from the subscription, unless the replay has.
func (l *liveStream) forward(ctx context.Context, event *wotan.MessageEvent) error {
	topic := event.Message.RoomID
	// A deletion carries only the message ID; it was sent as a PUBLISHED
	// event, a phantom empty message with seq 0.
	eventType := chatpb.TopicEventType_TOPIC_MESSAGE_PUBLISHED
	if event.Type == wotan.EventMessageDeleted {
		eventType = chatpb.TopicEventType_TOPIC_MESSAGE_DELETED
	} else if through := l.through[topic]; through > 0 && event.Message.Seq <= through {
		return nil
	}
	return l.send(ctx, l.messageEvent(topic, event.Message, event.Timestamp, eventType))
}

func (l *liveStream) send(ctx context.Context, ev *chatpb.TopicEvent) error {
	if err := l.stream.Send(ev); err != nil {
		logger.FromContext(ctx).Error().
			Err(err).
			Str("topic", ev.Topic).
			Msg("stream_send_error")
		metrics.StreamErrors.WithLabelValues(ev.Topic, "send_error").Inc()
		return status.Error(codes.Aborted, "failed to send message")
	}
	if ev.Seq > 0 {
		l.top = max(l.top, ev.Seq)
		l.sent[ev.Seq%sentWindow] = max(l.sent[ev.Seq%sentWindow], ev.Seq)
	}
	metrics.StreamMessagesSent.WithLabelValues(ev.Topic, "MESSAGE_PUBLISHED").Inc()
	return nil
}

// joinNewTopics joins topics matching the pattern that came to exist since
// the last look, and tells the client (TOPIC_SUBSCRIPTION_ADDED).
//
// A topic's room is created by its first publish, and found here up to a
// tick later, so what it took before that (its first message at least) had
// no subscriber to reach. Every such message above startSeq is replayed from
// the ring; one that is in the subscription as well is skipped there.
//
// ending is the last look before a full stream ends: only what is below the
// highest seq sent goes out, since the client comes back for the rest.
func (l *liveStream) joinNewTopics(ctx context.Context, ending bool) error {
	for _, topic := range l.matchingTopics(l.pattern) {
		if _, joined := l.through[topic]; joined {
			continue
		}
		l.wotan.Join(l.sub, topic)
		l.loss.watch(topic)
		upper := l.top
		if !ending {
			upper = l.roomManager.LastSeq()
			select {
			case <-l.sub.Full: // upper is above what the subscription missed
				return nil
			default:
			}
		}
		logger.FromContext(ctx).Info().
			Str("topic", topic).
			Str("pattern", l.pattern).
			Msg("discovered_new_topic")
		if err := l.send(ctx, &chatpb.TopicEvent{
			Topic:     topic,
			Type:      chatpb.TopicEventType_TOPIC_SUBSCRIPTION_ADDED,
			CreatedAt: timestamppb.Now(),
		}); err != nil {
			return err
		}
		if err := l.sendHeld(ctx, topic, l.startSeq, upper, true); err != nil {
			return err
		}
		l.through[topic] = max(upper, l.startSeq)
	}
	return nil
}

// sendOvertaken sends, before a full stream ends, the held messages it was
// not sent below the highest seq it was: the client comes back for what is
// above that seq only.
func (l *liveStream) sendOvertaken(ctx context.Context) error {
	if err := l.joinNewTopics(ctx, true); err != nil {
		return err
	}
	for topic := range l.through {
		if err := l.sendHeld(ctx, topic, max(l.from, l.top-sentWindow), l.top, false); err != nil {
			return err
		}
	}
	return nil
}

// sendHeld sends what topic holds with after < seq <= upper and was not sent
// before. first is the first read of a topic: what has left it by now is
// counted as gone.
func (l *liveStream) sendHeld(ctx context.Context, topic string, after, upper int64, first bool) error {
	rm, err := l.roomManager.Get(topic)
	if err != nil {
		return nil // deleted meanwhile
	}
	held, gone := rm.Buffer.ReadAfter(after, 0)
	if first && gone {
		l.loss.count(ctx, topic, after)
	}
	for _, msg := range held {
		if msg.Seq > upper {
			break
		}
		if l.sent[msg.Seq%sentWindow] == msg.Seq {
			continue
		}
		if err := l.send(ctx, l.messageEvent(topic, msg, msg.Timestamp, chatpb.TopicEventType_TOPIC_MESSAGE_PUBLISHED)); err != nil {
			return err
		}
	}
	return nil
}

// lossCount counts, for one stream, that messages left their room before the
// client read them: no reconnect brings them back.
type lossCount struct {
	pattern, member string
	said            bool
}

// watch puts topic's series at zero: one that first shows at 1 is no
// increase to Prometheus.
func (c *lossCount) watch(topic string) {
	metrics.StreamErrors.WithLabelValues(topic, "gone_before_read").Add(0)
}

func (c *lossCount) count(ctx context.Context, topic string, after int64) {
	metrics.StreamErrors.WithLabelValues(topic, "gone_before_read").Inc()
	if !c.said { // once a stream: a reader that stays behind loses in every round
		c.said = true
		logger.FromContext(ctx).Warn().
			Str("topic", topic).
			Str("topic_pattern", c.pattern).
			Str("member", c.member).
			Int64("after_seq", after).
			Msg("messages_gone_before_read")
	}
}

// replayNearlyLevel is the most messages a replay round may have sent for
// StreamTopics to call the client level and open its live subscription;
// it is well under streamBuffer.
const replayNearlyLevel = 50

// matchingTopics lists the topics that exist now and match pattern.
func (s *TopicService) matchingTopics(pattern string) []string {
	var out []string
	for _, rm := range s.roomManager.List() {
		if MatchTopic(pattern, rm.ID) {
			out = append(out, rm.ID)
		}
	}
	return out
}

// replay sends the held messages of topics with since < seq <= upper, merged
// in seq order, so a replay cut short never leaves a lower seq unsent behind
// the client's cursor. It returns how many it sent. A client that has read
// up to since (> 0) has lost what a topic pushed out above it: counted in
// loss, once per topic and replay.
func (s *TopicService) replay(ctx context.Context, stream chatpb.TopicStream_StreamTopicsServer, topics []string, since, upper int64, loss *lossCount) (int, error) {
	type held struct {
		topic string
		msg   *ringbuffer.Message
	}
	var msgs []held
	for _, topic := range topics {
		rm, err := s.roomManager.Get(topic)
		if err != nil {
			continue
		}
		buffered, gone := rm.Buffer.ReadAfter(since, 0)
		if gone && since > 0 {
			loss.count(ctx, topic, since)
		}
		for _, msg := range buffered {
			if msg.Seq > upper {
				break
			}
			msgs = append(msgs, held{topic, msg})
		}
	}
	sort.Slice(msgs, func(i, j int) bool { return msgs[i].msg.Seq < msgs[j].msg.Seq })

	for _, h := range msgs {
		event := s.messageEvent(h.topic, h.msg, h.msg.Timestamp, chatpb.TopicEventType_TOPIC_MESSAGE_PUBLISHED)
		if err := stream.Send(event); err != nil {
			logger.FromContext(ctx).Error().
				Err(err).
				Str("topic", h.topic).
				Msg("stream_send_error_historical")
			metrics.StreamErrors.WithLabelValues(h.topic, "send_error").Inc()
			return 0, status.Error(codes.Aborted, "failed to send message")
		}
		metrics.StreamMessagesSent.WithLabelValues(h.topic, "MESSAGE_PUBLISHED").Inc()
	}
	return len(msgs), nil
}

// codedError returns a gRPC status error and puts the wotan-memory-03
// structured code on the call's x-wotan-error trailer (S-TRUE-WIRE Step
// 145). Called without a server stream in ctx (a direct call in a test),
// SetTrailer fails and only the status error is returned.
func codedError(ctx context.Context, c codes.Code, wc wotanerr.Code, msg string) error {
	_ = grpclib.SetTrailer(ctx, metadata.Pairs(wotanerr.TrailerKey, wc.Hex())) // #nosec G104 -- no stream means no trailer; the status error still carries the refusal
	return status.Error(c, msg)
}

// PublishTopic implements the gRPC PublishTopic method.
// Publishes a message to a topic and returns metadata including message ID and sequence number.
func (s *TopicService) PublishTopic(
	ctx context.Context,
	req *chatpb.TopicPublishRequest,
) (*chatpb.TopicPublishResponse, error) {
	// Validate request
	if req.Topic == "" {
		logger.FromContext(ctx).Warn().Msg("topic_required")
		return nil, status.Error(codes.InvalidArgument, "topic is required")
	}
	if !topicpattern.ValidTopic(req.Topic) {
		logger.FromContext(ctx).Warn().Msg("topic_invalid")
		return nil, status.Error(codes.InvalidArgument, "invalid topic")
	}

	if len(req.Payload) == 0 {
		logger.FromContext(ctx).Warn().
			Str("topic", req.Topic).
			Msg("payload_required")
		return nil, status.Error(codes.InvalidArgument, "payload is required")
	}
	// Once taken, a message no event can carry breaks every subscriber's
	// stream, and breaks it again on the replay after each reconnect.
	if n := proto.Size(req); n > MaxMessageBytes-eventOverhead {
		logger.FromContext(ctx).Warn().Str("topic", req.Topic).Int("bytes", n).Msg("publish_too_large")
		return nil, status.Errorf(codes.InvalidArgument, "message too large: at most %d bytes", MaxMessageBytes-eventOverhead)
	}

	identity, err := s.callerIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if s.Permissions != nil {
		if ok, reason := s.Permissions.Permit(identity, "publish", req.Topic); !ok {
			logger.FromContext(ctx).Warn().
				Str("topic", req.Topic).
				Str("reason", reason).
				Msg("topic_publish_not_permitted")
			return nil, codedError(ctx, codes.PermissionDenied, wotanerr.UnauthorizedPublish, "this identity may not publish to that topic")
		}
	}

	// Authorize the sender first (read-only checks; nothing is created yet).
	var senderID uuid.UUID
	var autoPublisher string // set when the caller sent no sender_id
	if req.SenderId != "" {
		var err error
		senderID, err = uuid.Parse(req.SenderId)
		if err != nil {
			logger.FromContext(ctx).Warn().
				Err(err).
				Str("topic", req.Topic).
				Str("sender_id", req.SenderId).
				Msg("invalid_sender_id")
			return nil, status.Error(codes.InvalidArgument, "invalid sender_id")
		}

		// Verify sender is approved
		if !s.memberManager.IsApproved(senderID) {
			logger.FromContext(ctx).Warn().
				Str("topic", req.Topic).
				Str("sender_id", senderID.String()).
				Msg("sender_not_approved")
			return nil, codedError(ctx, codes.PermissionDenied, wotanerr.UnauthorizedPublish, "sender not approved")
		}
		// A sender_id is no secret (every subscriber sees it as a
		// message's sender_id): with auth on, a caller publishes only
		// through its own members, which carry its verified subject.
		if identity != nil {
			if m, err := s.memberManager.Get(senderID); err != nil || m.Name != identity.Subject {
				logger.FromContext(ctx).Warn().
					Str("topic", req.Topic).
					Str("caller", identity.Subject).
					Msg("sender_belongs_to_another_identity")
				return nil, codedError(ctx, codes.PermissionDenied, wotanerr.UnauthorizedPublish, "sender belongs to another identity")
			}
		}
	} else {
		// No sender_id. Previously this branch created a member and approved it
		// unconditionally, so the IsApproved check above was bypassed simply by
		// omitting the field. Gate it on the same allowlist the HTTP path uses,
		// with the same "service" default for an unnamed internal caller.
		//
		// With auth on, the verified subject is the publisher: it decides
		// approval and names the member (and is the sender a signature must
		// cover); display_name is a label only (ADR-103 §6).
		displayName := req.Metadata["display_name"]
		if displayName == "" {
			displayName = defaultPublisherDisplayName
		}
		if s.AutoApprove != nil && !s.AutoApprove.IsAutoApproved(identity, displayName) {
			logger.FromContext(ctx).Warn().
				Str("topic", req.Topic).
				Str("display_name", displayName).
				Msg("publisher_not_auto_approved")
			return nil, codedError(ctx, codes.PermissionDenied, wotanerr.UnauthorizedPublish, "publisher not approved")
		}

		autoPublisher = displayName
		if identity != nil {
			autoPublisher = identity.Subject
		}
	}

	// ADR-043 #2 / ADR-105: config.* and drift.* (and any configured signed
	// prefix) take only ML-DSA signed messages, each prefix from its own
	// keys. Checked only after the sender is authorized, so a caller the
	// allowlist refuses never costs an ML-DSA verify (LICH-012 L12b: trusted
	// keys are public, so anyone can make a request reach it). The
	// signature is recorded as used (Accept) only once the message is taken,
	// below.
	//
	// The sender a signature covers is the request's sender_id or, for a
	// publisher authorized by display_name, that name: the signature binds
	// the identity Wotan authorized, and subscribers get it back as the
	// event's sender_id to re-verify against.
	var signed *signing.Signed
	var verifier *signing.TopicVerifier
	signedSender := req.SenderId
	if signedSender == "" {
		signedSender = autoPublisher
	}
	if prefix := s.policy.PrefixFor(req.Topic); prefix != "" {
		if len(req.Signature) == 0 || len(req.PublicKey) == 0 {
			logger.FromContext(ctx).Warn().
				Str("topic", req.Topic).
				Msg("signed_topic_unsigned")
			return nil, codedError(ctx, codes.InvalidArgument, wotanerr.SignatureRequired, prefix+"* topics require ML-DSA signature")
		}
		// Fail closed. No verifier (no policy) refuses signed-prefix
		// publishes, never waves them through unchecked.
		var ok bool
		verifier, ok = s.policy.VerifierFor(req.Topic)
		if !ok {
			logger.FromContext(ctx).Error().
				Str("topic", req.Topic).
				Msg("signed_topic_verifier_unavailable")
			return nil, codedError(ctx, codes.PermissionDenied, wotanerr.SignatureUnverifiable, "signature verification unavailable")
		}
		// The signature covers these bytes; the stored copy is a string
		// that JSON encoding rewrites unless it is valid UTF-8, and a
		// standby verifies the stored copy (FND-020). Refuse what could not
		// survive storage intact.
		if !utf8.Valid(req.Payload) {
			logger.FromContext(ctx).Warn().
				Str("topic", req.Topic).
				Msg("signed_topic_payload_not_utf8")
			return nil, status.Error(codes.InvalidArgument, prefix+"* payloads must be valid UTF-8: the signature is verified over the stored copy")
		}
		signed = &signing.Signed{
			Signature: req.Signature, PublicKey: req.PublicKey, Algorithm: req.Algorithm, SignedAtUnixMs: req.SignedAtUnixMs,
		}
		if err := verifier.Verify(req.Topic, signedSender, req.Payload, *signed); err != nil {
			logger.FromContext(ctx).Warn().
				Err(err).
				Str("topic", req.Topic).
				Msg("signed_topic_signature_invalid")
			return nil, codedError(ctx, codes.PermissionDenied, wotanerr.SignatureInvalid, "signature verification failed: "+err.Error())
		}
	}

	// The unnamed publisher's member: one per (topic, name), made only for a
	// publish that passed every check above.
	if autoPublisher != "" {
		publisher, err := s.memberManager.EnsureApproved(req.Topic, autoPublisher, "topic-auto-approve")
		if err != nil {
			logger.FromContext(ctx).Warn().Err(err).Str("topic", req.Topic).Msg("publisher_refused")
			return nil, status.Error(codes.ResourceExhausted, err.Error())
		}
		senderID = publisher.ID
	}

	// The room exists only once a publish is authorized: an unauthorized
	// caller must not be able to create rooms by naming topics.
	creator := ""
	if identity != nil {
		creator = identity.Subject
	}
	rm, err := s.roomManager.GetOrCreateAs(creator, req.Topic, req.Topic)
	if err != nil {
		logger.FromContext(ctx).Warn().Err(err).Str("topic", req.Topic).Msg("room_refused")
		return nil, status.Error(codes.ResourceExhausted, err.Error())
	}

	// Recorded as used only now: a publish refused for want of a room or a
	// member may be sent again as it is.
	if signed != nil {
		if err := verifier.Accept(*signed); err != nil {
			logger.FromContext(ctx).Warn().Err(err).Str("topic", req.Topic).Msg("signed_topic_replay")
			return nil, codedError(ctx, codes.PermissionDenied, wotanerr.SignatureInvalid, "signature verification failed: "+err.Error())
		}
	}

	// Send message to room's ring buffer, with its signature if it has one.
	var sig *ringbuffer.Signature
	if signed != nil {
		sig = &ringbuffer.Signature{
			Sender:         signedSender,
			Signature:      bytes.Clone(signed.Signature),
			PublicKey:      bytes.Clone(signed.PublicKey),
			Algorithm:      signed.Algorithm,
			SignedAtUnixMs: signed.SignedAtUnixMs,
		}
	}
	msg, overwritten := rm.SendVerifiedMessage(senderID, identity.ServiceSubject(), string(req.Payload), sig)

	// Persist like the HTTP path: async, so the caller never waits on disk,
	// and on a context of its own, because the RPC's is cancelled when this
	// returns, before the write lands. A store error is logged, not returned:
	// the message is already in the ring buffer and on its way out.
	//
	// A signed message is waited for, up to signedPersistWait: until it is in
	// the log, a crash would forget that its signature was used, and from
	// here on every subscriber has it.
	if s.Store != nil {
		// The signature is persisted with the message: replication sends
		// the WAL, and a standby must receive it signed (FND-020).
		storeMsg := &store.Message{ID: msg.ID, CreatorID: msg.CreatorID, RoomID: msg.RoomID, Content: msg.Content, Timestamp: msg.Timestamp, Signed: msg.Signed}
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
		log := logger.FromContext(ctx)
		topic := req.Topic
		written := make(chan struct{})
		go func() {
			defer close(written)
			defer cancel()
			if _, _, err := s.Store.Push(pctx, storeMsg); err != nil {
				log.Warn().Err(err).Str("topic", topic).Msg("failed to persist message to store")
			}
		}()
		if signed != nil {
			select {
			case <-written:
			case <-time.After(signedPersistWait):
				log.Warn().Str("topic", topic).Msg("signed message not in the store yet, going on")
			}
		}
	}

	// Publish event through wotan pub/sub
	s.wotan.PublishMessageCreated(msg)

	// The seq the ring buffer assigned: the same number replay pages by.
	seq := msg.Seq

	logger.FromContext(ctx).Debug().
		Str("topic", req.Topic).
		Str("message_id", msg.ID.String()).
		Str("sender_id", senderID.String()).
		Int64("seq", seq).
		Msg("topic_message_published")

	if m := metrics.Get(); m != nil {
		m.RecordMessageCreated(req.Topic, overwritten)
	}

	return &chatpb.TopicPublishResponse{
		MessageId: msg.ID.String(),
		Seq:       seq,
		CreatedAt: timestamppb.New(msg.Timestamp),
	}, nil
}

// TopicPing implements the gRPC TopicPing method for keep-alive and stats.
// Returns status, active stream count, and total topic count.
func (s *TopicService) TopicPing(ctx context.Context, req *chatpb.TopicPingRequest) (*chatpb.TopicPongResponse, error) {
	logger.FromContext(ctx).Debug().Msg("topic_ping_received")

	topicCount := s.roomManager.Count()
	activeStreams := s.activeStreams.Load()

	return &chatpb.TopicPongResponse{
		Status:        "ok",
		Timestamp:     timestamppb.Now(),
		ActiveStreams: activeStreams,
		TotalTopics:   int64(topicCount),
	}, nil
}

// String returns a string representation of the service
func (s *TopicService) String() string {
	return fmt.Sprintf("TopicService{topics=%d, active_streams=%d, subscriptions=%d}",
		s.roomManager.Count(),
		s.activeStreams.Load(),
		s.wotan.GetTotalSubscriptions(),
	)
}
