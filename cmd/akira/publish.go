// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/health"
	"unheaded/pkg/metrics"
	"unheaded/pkg/transport"
	"unheaded/pkg/wotansig"
)

// signingPublisher is the part of the Wotan client Akira publishes with
// (wotanClient.Client.PublishWithSigner).
type signingPublisher interface {
	PublishWithSigner(ctx context.Context, topic string, payload []byte, signer *wotansig.TopicSigner) error
}

// wotanPublisher publishes Akira's messages. system.health.consensus and
// system.health.remediate are signed topics (S-IRON-GATE Phase 9, M-053):
// with the key HEALTH_SIGNING_KEY_FILE names they go out ML-DSA signed
// over gRPC; without one they are refused here, logged once per topic and
// counted, never sent unsigned. Reports (system.health.reports) are not
// signed and always go out.
type wotanPublisher struct {
	pub     signingPublisher
	signer  *wotansig.TopicSigner
	refused *metrics.CounterVec

	mu     sync.Mutex
	warned map[string]bool
}

func newWotanPublisher(pub signingPublisher, signer *wotansig.TopicSigner, reg *metrics.Registry) *wotanPublisher {
	cv := metrics.NewCounterVec("akira_signed_publish_refused_total",
		"Messages Akira did not publish because the topic is signed and HEALTH_SIGNING_KEY_FILE is not set.",
		nil, []string{"topic"})
	if err := reg.Register(cv); err != nil {
		log.Error().Err(err).Msg("akira_signed_publish_refused_total not registered")
	}
	return &wotanPublisher{pub: pub, signer: signer, refused: cv, warned: map[string]bool{}}
}

// publish sends v on topic. An error means Wotan may not have it and another
// try may help; what will never go out (no key, no JSON) is nil.
func (p *wotanPublisher) publish(topic string, v interface{}) error {
	payload, err := json.Marshal(v)
	if err != nil {
		log.Error().Err(err).Str("topic", topic).Msg("message cannot be encoded")
		return nil
	}
	if p.signer == nil && wotansig.RequiresSignature(topic) {
		p.refused.WithLabelValues(topic).Inc()
		p.mu.Lock()
		first := !p.warned[topic]
		p.warned[topic] = true
		p.mu.Unlock()
		if first {
			log.Error().Str("topic", topic).Str("env", wotansig.HealthKeyEnv).
				Msg("not publishing a signed topic: no health signing key (set HEALTH_SIGNING_KEY_FILE and enrol its public key in Wotan's signed_prefixes); counted in akira_signed_publish_refused_total")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.pub.PublishWithSigner(ctx, topic, payload, p.signer); err != nil {
		log.Warn().Err(err).Str("topic", topic).Msg("publish failed")
		return err
	}
	return nil
}

// maxOutbox is how many reports wait for Wotan: several sweeps' worth.
const maxOutbox = 1024

// consensusMessage is the system.health.consensus payload.
type consensusMessage struct {
	health.Verdict
	Node string `json:"node"`
	Time int64  `json:"time"` // Unix ms of the change, not of the send
}

// outbox sends messages from its own goroutine. The sweep used to send them
// itself: a Wotan that takes the connection and does not answer cost it 10 s
// a message, and Akira stopped checking when it mattered.
//
// Reports go out in order and once; the next sweep makes new ones. When their
// queue is full the new one is dropped, and it says so once until there is
// room. A change of severity and a suggestion are said once by the sweep, so
// they are kept here until Wotan has them: the newest per service, ahead of
// the reports. One that failed is tried again every retryEvery.
type outbox struct {
	reports    chan outMessage
	wake       chan struct{} // a state was put, or the outbox closes
	done       chan struct{}
	send       func(topic string, v interface{}) error
	retryEvery time.Duration

	mu      sync.Mutex
	full    bool
	closing bool
	states  map[stateKey]*outState
	seq     uint64
	retryAt time.Time // not before: the failed ones
}

type outMessage struct {
	topic string
	v     interface{}
}

type stateKey struct{ topic, service string }

type outState struct {
	outMessage
	seq    uint64 // its place in line
	failed bool
}

func newOutbox(send func(topic string, v interface{}) error, retryEvery time.Duration, reg *metrics.Registry) *outbox {
	o := &outbox{
		reports: make(chan outMessage, maxOutbox), wake: make(chan struct{}, 1), done: make(chan struct{}),
		send: send, retryEvery: retryEvery, states: map[stateKey]*outState{},
	}
	waiting := metrics.NewFuncGauge("akira_unsent_changes",
		"Severity changes and remediation suggestions Wotan has not taken yet; they are sent again until it does.",
		nil, func() float64 { return float64(o.unsent()) })
	if err := reg.Register(waiting); err != nil {
		log.Error().Err(err).Msg("akira_unsent_changes not registered")
	}
	go o.run()
	return o
}

// publish queues v for topic and never waits.
func (o *outbox) publish(topic string, v interface{}) {
	switch m := v.(type) {
	case consensusMessage:
		o.put(topic, m.Service, v, !remediable(m.Severity))
		return
	case remediateSuggestion:
		o.put(topic, m.Service, v, false)
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	select {
	case o.reports <- outMessage{topic, v}:
		o.full = false
	default:
		if !o.full {
			log.Error().Int("waiting", maxOutbox).Str("topic", topic).Msg("Wotan does not keep up: dropping messages")
		}
		o.full = true
	}
}

// put makes v the one message to send on topic for service. recovered: the
// service is below CRITICAL, so a suggestion still waiting is out of date.
func (o *outbox) put(topic, service string, v interface{}, recovered bool) {
	o.mu.Lock()
	if recovered {
		delete(o.states, stateKey{topicRemediate, service})
	}
	key := stateKey{topic, service}
	if _, known := o.states[key]; !known && len(o.states) >= maxOutbox {
		// Service names come from peers too: the one waiting longest goes.
		if oldest, st := o.first(func(*outState) bool { return true }); st != nil {
			delete(o.states, oldest)
			log.Error().Str("topic", oldest.topic).Str("service", oldest.service).Msg("Wotan does not keep up: dropping a severity change")
		}
	}
	o.seq++
	o.states[key] = &outState{outMessage: outMessage{topic, v}, seq: o.seq}
	o.mu.Unlock()
	o.kick()
}

func (o *outbox) kick() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *outbox) unsent() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.states)
}

// first is the state longest in line among those ok admits. Caller holds o.mu.
func (o *outbox) first(ok func(*outState) bool) (key stateKey, st *outState) {
	for k, s := range o.states {
		if ok(s) && (st == nil || s.seq < st.seq) {
			key, st = k, s
		}
	}
	return key, st
}

// sendStates sends every state that is due: a new one at once, a failed one
// from retryAt on. After a failure the failed ones wait again, all of them, so
// that with a Wotan that hangs the reports get their turn.
func (o *outbox) sendStates() {
	for {
		o.mu.Lock()
		due := !time.Now().Before(o.retryAt)
		key, st := o.first(func(s *outState) bool { return !s.failed || due })
		o.mu.Unlock()
		if st == nil {
			return
		}
		err := o.send(st.topic, st.v)
		o.mu.Lock()
		current := o.states[key] == st // else a newer one took its place meanwhile
		switch {
		case err == nil:
			if current {
				delete(o.states, key)
			}
			if st.failed {
				log.Info().Str("topic", st.topic).Str("service", key.service).Msg("Wotan has the change it had not taken")
			}
		default:
			o.retryAt = time.Now().Add(o.retryEvery)
			if current {
				st.failed = true
				o.seq++
				st.seq = o.seq
			}
		}
		o.mu.Unlock()
	}
}

func (o *outbox) run() {
	defer close(o.done)
	retry := time.NewTicker(o.retryEvery)
	defer retry.Stop()
	for {
		o.sendStates()
		select {
		case <-o.wake:
			o.mu.Lock()
			closing := o.closing
			o.mu.Unlock()
			if closing {
				o.drain()
				return
			}
		case <-retry.C:
		case m := <-o.reports:
			_ = o.send(m.topic, m.v) // logged there; the next sweep reports again
		}
	}
}

// drain sends what is queued, each message once.
func (o *outbox) drain() {
	o.sendStates()
	for {
		select {
		case m := <-o.reports:
			_ = o.send(m.topic, m.v)
		default:
			return
		}
	}
}

// close sends what is queued and ends the outbox. No publish may follow.
func (o *outbox) close() {
	o.mu.Lock()
	o.closing = true
	o.mu.Unlock()
	o.kick()
	<-o.done
}

// loadHealthSigner loads the key HEALTH_SIGNING_KEY_FILE names: nil when
// unset (Akira then refuses its signed topics), an error when it names a
// key that cannot be used (Akira refuses to start).
func loadHealthSigner() (*wotansig.TopicSigner, error) {
	return wotansig.SignerFromEnv(wotansig.HealthKeyEnv)
}

// wotanGRPCAddr is --wotan-grpc, or the --wotan host on Wotan's gRPC port.
func wotanGRPCAddr(httpAddr, grpcAddr string) string {
	return transport.WotanGRPCAddr(httpAddr, grpcAddr)
}
