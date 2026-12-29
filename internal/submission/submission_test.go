// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package submission_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/croessner/syncbinder/internal/submission"
	"github.com/croessner/syncbinder/internal/submission/submissionv1"
	"github.com/croessner/syncbinder/internal/testpki"
)

type switchPost struct {
	submissionv1.UnimplementedSubmissionServiceServer

	answer func(b *submissionv1.Begin, content []byte) (*submissionv1.SubmitResponse, error)
	early  bool
	status func(r *submissionv1.StatusRequest) (*submissionv1.StatusResponse, error)
}

func (s *switchPost) Submit(st submissionv1.SubmissionService_SubmitServer) error {
	m, err := st.Recv()
	if err != nil {
		return err
	}

	var content []byte

	for !s.early {
		c, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}

		content = append(content, c.GetChunk()...)
	}

	r, err := s.answer(m.GetBegin(), content)
	if err != nil {
		return err
	}

	return st.SendAndClose(r)
}

func (s *switchPost) Status(_ context.Context, r *submissionv1.StatusRequest) (*submissionv1.StatusResponse, error) {
	return s.status(r)
}

func client(t *testing.T, s *switchPost) *submission.Client {
	t.Helper()

	ca := testpki.NewCA(t, "ca")
	pool := ca.Pool()

	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{ca.Server(t, "localhost").Cert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13,
	})))
	submissionv1.RegisterSubmissionServiceServer(srv, s)

	go func() { _ = srv.Serve(l) }()

	t.Cleanup(srv.Stop)

	c, err := submission.New(submission.Config{
		Endpoint: l.Addr().String(), Instance: "submission", Timeout: 5 * time.Second,
		TLS: &tls.Config{RootCAs: pool, ServerName: "localhost", Certificates: []tls.Certificate{ca.Client(t, "syncbinder").Cert}, MinVersion: tls.VersionTLS13},
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(c.Close)

	return c
}

func TestSubmit(t *testing.T) {
	first := time.UnixMilli(1_767_000_000_123)
	job := submission.Job{ID: "j1", Account: "max@example.org", First: first, From: "max@example.org", To: "eva@example.net", Content: bytes.Repeat([]byte("0123456789abcdef"), 10_000)}

	s := &switchPost{}
	c := client(t, s)

	s.answer = func(b *submissionv1.Begin, content []byte) (*submissionv1.SubmitResponse, error) {
		sum := sha256.Sum256(job.Content)
		if j := b.GetJob(); j.GetInstance() != "submission" || j.GetAccount() != job.Account || j.GetId() != "j1" || b.GetFirstDispatchMs() != first.UnixMilli() ||
			b.GetReversePath() != job.From || len(b.GetRecipients()) != 1 || b.GetRecipients()[0].GetAddress() != job.To || !bytes.Equal(b.GetSha256(), sum[:]) ||
			!bytes.Equal(content, job.Content) || b.GetSmtputf8() || b.GetEightBit() {
			t.Error(b)
		}

		return &submissionv1.SubmitResponse{Outcome: submissionv1.Outcome_OUTCOME_ACCEPTED, QueueId: "Q1"}, nil
	}

	if a, text := c.Submit(t.Context(), job); a != submission.Accepted || text != "Q1" {
		t.Error(a, text)
	}

	reply := func(code uint32) *submissionv1.SubmitResponse {
		return &submissionv1.SubmitResponse{Outcome: submissionv1.Outcome_OUTCOME_REFUSED, Reply: &submissionv1.Reply{Code: code, Enhanced: "5.1.1", Text: "no\r\nsuch user"}}
	}

	for _, k := range []struct {
		early  bool
		answer *submissionv1.SubmitResponse
		err    error
		want   submission.Answer
		text   string
	}{
		{true, reply(550), nil, submission.Refused, "550 5.1.1 no such user"},
		{false, reply(451), nil, submission.Postponed, "451 5.1.1 no such user"},
		{false, &submissionv1.SubmitResponse{Outcome: submissionv1.Outcome_OUTCOME_STALE}, nil, submission.Lost, "OUTCOME_STALE"},
		{false, &submissionv1.SubmitResponse{Outcome: submissionv1.Outcome_OUTCOME_CONFLICT}, nil, submission.Lost, "OUTCOME_CONFLICT"},
		{false, &submissionv1.SubmitResponse{}, nil, submission.Open, "an unknown answer"},
		{false, nil, status.Error(codes.PermissionDenied, "secret detail"), submission.Postponed, "no answer: PermissionDenied"},
		{false, nil, status.Error(codes.InvalidArgument, "secret detail"), submission.Refused, "no answer: InvalidArgument"},
		{false, nil, status.Error(codes.Unavailable, "x"), submission.Open, "no answer: Unavailable"},
	} {
		s.early, s.answer = k.early, func(*submissionv1.Begin, []byte) (*submissionv1.SubmitResponse, error) { return k.answer, k.err }
		if a, text := c.Submit(t.Context(), job); a != k.want || text != k.text {
			t.Errorf("%v %q instead of %v %q", a, text, k.want, k.text)
		}
	}
}

func TestFollow(t *testing.T) {
	s := &switchPost{}
	c := client(t, s)

	const (
		deferred  = submissionv1.State_STATE_DEFERRED
		delivered = submissionv1.State_STATE_DELIVERED
		relayed   = submissionv1.State_STATE_RELAYED
		failed    = submissionv1.State_STATE_FAILED
		uncertain = submissionv1.State_STATE_UNCERTAIN
	)

	for _, k := range []struct {
		deliveries uint32
		states     []submissionv1.State
		want       submission.State
		ended      bool
	}{
		{1, nil, submission.Underway, false},
		{1, []submissionv1.State{deferred}, submission.Underway, false},
		{1, []submissionv1.State{delivered}, submission.Delivered, true},
		{2, []submissionv1.State{delivered}, submission.Delivered, false},
		{2, []submissionv1.State{delivered, relayed}, submission.Relayed, true},
		{2, []submissionv1.State{failed, delivered}, submission.Failed, true},
		{1, []submissionv1.State{uncertain}, submission.Unknown, true},
	} {
		s.status = func(r *submissionv1.StatusRequest) (*submissionv1.StatusResponse, error) {
			if r.GetJob().GetId() != "j1" || r.GetJob().GetAccount() != "max" {
				t.Error(r)
			}

			a := &submissionv1.StatusResponse{Deliveries: k.deliveries, LastSeq: int64(len(k.states))}
			for n, st := range k.states {
				a.Statuses = append(a.Statuses, &submissionv1.Status{Seq: int64(n + 1), State: st, Code: 250})
			}

			return a, nil
		}

		if p, err := c.Follow(t.Context(), "max", "j1", 0); err != nil || p.State != k.want || p.Ended != k.ended || p.Seen != int64(len(k.states)) {
			t.Errorf("%v: %+v, %v", k.states, p, err)
		}
	}

	s.status = func(*submissionv1.StatusRequest) (*submissionv1.StatusResponse, error) {
		return nil, status.Error(codes.NotFound, "")
	}

	if _, err := c.Follow(t.Context(), "max", "j1", 0); !errors.Is(err, submission.ErrForgotten) {
		t.Error(err)
	}
}
