// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/identity"
	wt "unheaded/pkg/webauthn/webauthntest"
)

// One rule for every change of a person's factors at the host: what was
// begun before it is refused after it, whatever key it uses.

type begunEnrolment struct {
	tok    string
	finish map[string]any
}

func (r *mfaRig) beginEnrolment(t *testing.T, tok string, begin map[string]any) begunEnrolment {
	t.Helper()
	code, out := r.post(t, "/mfa/enrol/begin", tok, begin)
	if code != 200 {
		t.Fatalf("begin: %d %v", code, out)
	}
	chal, _ := base64.RawURLEncoding.DecodeString(out["public_key"].(map[string]any)["challenge"].(string))
	cd, att := wt.New(wt.ES256, mfaRPID, mfaOrigin).Register(chal)
	e := base64.RawURLEncoding.EncodeToString
	return begunEnrolment{tok, map[string]any{"enrol_ticket": out["enrol_ticket"], "name": "late", "client_data_json": e(cd), "attestation_object": e(att)}}
}

func TestHostActsEndWhatWasBegun(t *testing.T) {
	for name, act := range map[string]func(t *testing.T, r *mfaRig){
		"passwd": func(t *testing.T, r *mfaRig) { passwd(t, r.f.usersFile, "boss") },
		"key del": func(t *testing.T, r *mfaRig) {
			if c, _, errs := runKey(t, "key", "del", "boss", "k1", "--users-file", r.f.usersFile); c != 0 {
				t.Fatal(errs)
			}
		},
		"mfa reset": func(t *testing.T, r *mfaRig) {
			if c, _, errs := runKey(t, "mfa", "reset", "boss", "--yes", "--users-file", r.f.usersFile); c != 0 {
				t.Fatal(errs)
			}
		},
		"user del": func(t *testing.T, r *mfaRig) {
			if c, _, errs := runKey(t, "del", "boss", "--users-file", r.f.usersFile); c != 0 {
				t.Fatal(errs)
			}
		},
		"user del and add": func(t *testing.T, r *mfaRig) {
			cheapDefaults(t)
			if c, _, errs := runKey(t, "del", "boss", "--users-file", r.f.usersFile); c != 0 {
				t.Fatal(errs)
			}
			if c, _, errs := runCmd(t, mfaPassword+"\n", "user", "add", "boss", "--roles", "admin", "--password-stdin", "--users-file", r.f.usersFile); c != 0 {
				t.Fatal(errs)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, f := newAssertRig(t, "zhen-agentd")
			enrolment := r.beginEnrolment(t, r.touchToken(t), map[string]any{"password": mfaPassword})
			_, held := r.first(t, "boss")
			chal, chalS := newChallenge(t)
			svc := f.Bearer("zhen-agentd", serviceName)
			if c, out := r.postAuth(t, "/mfa/assert/begin", svc, map[string]any{"user": "boss", "challenge": chalS, "auth_time": r.clock.Now().Unix()}); c != 200 {
				t.Fatalf("assert begin: %d %v", c, out)
			}

			act(t, r)

			// k2 is the key that `key del` leaves.
			if c, out := r.second(t, held["ticket"].(string), assertionOf(r.k2, challengeOf(t, held))); c != 401 {
				t.Errorf("key step: %d %v, want 401", c, out)
			}
			if c, out := r.postAuth(t, "/mfa/assert/verify", svc, map[string]any{"user": "boss", "challenge": chalS, "assertion": assertionOf(r.k2, chal)}); c != 401 {
				t.Errorf("key check for a service: %d %v, want 401", c, out)
			}
			if c, out := r.post(t, "/mfa/enrol/finish", enrolment.tok, enrolment.finish); c != 401 {
				t.Errorf("enrolment: %d %v, want 401", c, out)
			}
			uf, err := readUsersFile(r.f.usersFile)
			if err != nil {
				t.Fatal(err)
			}
			if u := findUser(&uf, "boss"); u != nil {
				for _, k := range u.WebAuthn {
					if k.Name == "late" {
						t.Error("a key was added after the act")
					}
				}
			}
		})
	}
}

// A person with no key yet: the reset changes no key, and still ends the
// enrolment begun before it.
func TestMFAResetEndsAFirstEnrolment(t *testing.T) {
	r := newMFARig(t, nil)
	e := r.beginEnrolment(t, r.tokenOf(t, "nokey"), map[string]any{"password": mfaPassword, "code": r.hostCode(t, "nokey")})
	if c, _, errs := runKey(t, "mfa", "reset", "nokey", "--yes", "--users-file", r.f.usersFile); c != 0 {
		t.Fatal(errs)
	}
	if c, out := r.post(t, "/mfa/enrol/finish", e.tok, e.finish); c != 401 {
		t.Fatalf("finish after the reset: %d %v, want 401", c, out)
	}
}

// Another person's change ends nothing of boss's.
func TestHostActsOnAnotherEndNothing(t *testing.T) {
	r := newMFARig(t, nil)
	e := r.beginEnrolment(t, r.touchToken(t), map[string]any{"password": mfaPassword})
	_, held := r.first(t, "boss")
	if c, _, errs := runKey(t, "mfa", "reset", "nokey", "--yes", "--users-file", r.f.usersFile); c != 0 {
		t.Fatal(errs)
	}
	if c, _, errs := runKey(t, "del", "dev", "--users-file", r.f.usersFile); c != 0 {
		t.Fatal(errs)
	}
	if c, out := r.second(t, held["ticket"].(string), assertionOf(r.k2, challengeOf(t, held))); c != 200 {
		t.Fatalf("key step: %d %v", c, out)
	}
	if c, out := r.post(t, "/mfa/enrol/finish", e.tok, e.finish); c != 200 {
		t.Fatalf("enrolment: %d %v", c, out)
	}
}

// The same rule for a federated person, whose keys are in the Well: an
// enrolment finishes, unless their keys changed since it was begun.
func TestFederatedEnrolmentFollowsTheRule(t *testing.T) {
	r := newFedRig(t)
	u := r.add(t, "fake", "boss", "admin")
	tok, err := r.iss.signToken("fake:boss", "unheaded", nil, []string{"fed"}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	hostCode := func() string {
		var out, errb bytes.Buffer
		cur, err := r.mem.ByName(context.Background(), "fake:boss")
		if err != nil {
			t.Fatal(err)
		}
		if c := writeEnrolCode(r.state, "fake:boss", fedAsUser(cur).factorMark(), &out, &errb); c != 0 {
			t.Fatal(errb.String())
		}
		for _, l := range strings.Split(out.String(), "\n") {
			if l = strings.TrimSpace(l); codeShape.MatchString(l) {
				return l
			}
		}
		t.Fatal("no code")
		return ""
	}
	held := r.beginEnrolment(t, tok, map[string]any{"code": hostCode()})
	if err := r.mem.AddKey(context.Background(), u.ID, identity.Key{CredID: r.k1.CredID, COSEKey: r.k1.COSEKey(), Alg: r.k1.Alg, Name: "k1"}); err != nil {
		t.Fatal(err)
	}
	if c, out := r.post(t, "/mfa/enrol/finish", held.tok, held.finish); c != 401 {
		t.Fatalf("finish after the keys changed: %d %v, want 401", c, out)
	}
	if tok, err = r.iss.signToken("fake:boss", "unheaded", nil, []string{"fed", "hwk"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	next := r.beginEnrolment(t, tok, map[string]any{})
	if c, out := r.post(t, "/mfa/enrol/finish", next.tok, next.finish); c != 200 {
		t.Fatalf("finish with nothing changed: %d %v", c, out)
	}
}
