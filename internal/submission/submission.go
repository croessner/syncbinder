// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package submission hands mails to SwitchPost by its native contract. A mail
// has an ID there. So it can be handed over again after a call without an
// answer, and still goes out once.
package submission

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/croessner/syncbinder/internal/submission/submissionv1"
	"github.com/croessner/syncbinder/internal/trace"
)

const (
	chunk     = 64 << 10
	maxAnswer = 1 << 20
)

// Config says where SwitchPost is.
type Config struct {
	Endpoint string // host:port
	TLS      *tls.Config
	Instance string // the submission instance that is meant
	Timeout  time.Duration
}

// Client hands mails over.
type Client struct {
	conn     *grpc.ClientConn
	api      submissionv1.SubmissionServiceClient
	instance string
	timeout  time.Duration
}

// New prepares the connection. It does not connect yet.
func New(c Config) (*Client, error) {
	if c.TLS == nil {
		return nil, errors.New("submission: TLS is needed")
	}

	conn, err := grpc.NewClient("dns:///"+c.Endpoint,
		grpc.WithTransportCredentials(credentials.NewTLS(c.TLS.Clone())), grpc.WithUserAgent("syncbinder"), grpc.WithUnaryInterceptor(trace.Unary),
		// Only the outbox decides about a repetition.
		grpc.WithDisableRetry(), grpc.WithDisableServiceConfig(), grpc.WithNoProxy(),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxAnswer)),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           backoff.Config{BaseDelay: 250 * time.Millisecond, Multiplier: 1.6, Jitter: 0.2, MaxDelay: 3 * time.Second},
			MinConnectTimeout: 5 * time.Second,
		}),
	)
	if err != nil {
		return nil, errors.New("submission: invalid endpoint")
	}

	return &Client{conn: conn, api: submissionv1.NewSubmissionServiceClient(conn), instance: c.Instance, timeout: c.Timeout}, nil
}

// Close ends the connection.
func (c *Client) Close() { _ = c.conn.Close() }

// Job is one mail to one recipient. Every repetition has the same values.
type Job struct {
	ID, Account string
	First       time.Time // when it was handed over for the first time
	From, To    string
	Content     []byte
}

// Answer is the result of a handover.
type Answer int

// The answers.
const (
	Accepted  Answer = iota
	Refused          // for good
	Postponed        // nothing was queued, and later it may work
	Open             // the mail may be queued, and only a repetition tells
	Lost             // SwitchPost cannot say any more
)

func (a Answer) String() string {
	return [...]string{"accepted", "refused", "postponed", "open", "lost"}[a]
}

// Submit hands a mail over. The text explains a refusal, or holds the queue ID.
func (c *Client) Submit(ctx context.Context, j Job) (a Answer, text string) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	r, err := c.submit(ctx, j)
	if err != nil {
		text = "no answer: " + status.Code(err).String()

		// SwitchPost answers these before it takes a job.
		switch status.Code(err) {
		case codes.InvalidArgument: // it stays so
			return Refused, text
		case codes.FailedPrecondition, codes.Unauthenticated, codes.PermissionDenied:
			return Postponed, text
		default:
			return Open, text
		}
	}

	switch r.GetOutcome() {
	case submissionv1.Outcome_OUTCOME_ACCEPTED:
		return Accepted, r.GetQueueId()
	case submissionv1.Outcome_OUTCOME_REFUSED:
		reply := r.GetReply()
		if len(r.GetRefused()) > 0 {
			reply = r.GetRefused()[0].GetReply()
		}

		a = Refused
		if r.GetReply().GetCode()/100 == 4 {
			a = Postponed
		}

		return a, line(reply.GetCode(), reply.GetEnhanced(), reply.GetText())
	case submissionv1.Outcome_OUTCOME_CONFLICT, submissionv1.Outcome_OUTCOME_STALE:
		return Lost, r.GetOutcome().String()
	default:
		return Open, "an unknown answer"
	}
}

func line(code uint32, enhanced, text string) string {
	s := strings.Join(strings.Fields(fmt.Sprintf("%d %s %s", code, enhanced, text)), " ")

	return s[:min(len(s), 500)]
}

func ascii(s string) bool { return !strings.ContainsFunc(s, func(r rune) bool { return r > 126 }) }

func (c *Client) submit(ctx context.Context, j Job) (*submissionv1.SubmitResponse, error) {
	sum := sha256.Sum256(j.Content)

	st, err := c.api.Submit(ctx)
	if err != nil {
		return nil, err
	}

	err = st.Send(&submissionv1.SubmitRequest{Part: &submissionv1.SubmitRequest_Begin{Begin: &submissionv1.Begin{
		Job: c.job(j.Account, j.ID), FirstDispatchMs: j.First.UnixMilli(), ReversePath: j.From, Recipients: []*submissionv1.Recipient{{Address: j.To}},
		Smtputf8: !ascii(j.From + j.To), EightBit: !ascii(string(j.Content)), Length: uint64(len(j.Content)), Sha256: sum[:],
	}}})

	for rest := j.Content; err == nil && len(rest) > 0; {
		n := min(len(rest), chunk)
		err = st.Send(&submissionv1.SubmitRequest{Part: &submissionv1.SubmitRequest_Chunk{Chunk: rest[:n]}})
		rest = rest[n:]
	}

	// An early answer ends the stream.
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	return st.CloseAndRecv()
}

func (c *Client) job(account, id string) *submissionv1.Job {
	return &submissionv1.Job{Instance: c.instance, Account: account, Id: id}
}

// State is how far a delivery has come.
type State int

// The states.
const (
	Underway State = iota
	Relayed
	Delivered
	Failed
	Unknown // it may have arrived
)

// Progress is what became of a mail.
type Progress struct {
	State State
	Seen  int64
	Text  string
	Ended bool
}

// ErrForgotten is a mail that SwitchPost has no record of.
var ErrForgotten = errors.New("submission: the mail is not known")

// Follow asks what happened to a mail since the outcome with a number.
func (c *Client) Follow(ctx context.Context, account, id string, seen int64) (Progress, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	p := Progress{Seen: seen}

	// An alias can make several deliveries of one recipient. They have to be
	// looked at together, so all of them are read.
	r, err := c.api.Status(ctx, &submissionv1.StatusRequest{Job: c.job(account, id), Limit: 1000})

	switch {
	case status.Code(err) == codes.NotFound:
		return p, ErrForgotten
	case err != nil:
		return p, fmt.Errorf("submission: %s", status.Code(err))
	}

	p.Seen, p.Ended = r.GetLastSeq(), len(r.GetStatuses()) >= int(r.GetDeliveries()) && r.GetDeliveries() > 0

	for n, s := range r.GetStatuses() {
		state := map[submissionv1.State]State{
			submissionv1.State_STATE_DELIVERED: Delivered, submissionv1.State_STATE_RELAYED: Relayed, submissionv1.State_STATE_FAILED: Failed, submissionv1.State_STATE_UNCERTAIN: Unknown,
		}[s.GetState()]

		p.Ended = p.Ended && state != Underway // SwitchPost does not repeat what may have arrived

		if n == 0 || worse[state] > worse[p.State] {
			p.State, p.Text = state, line(s.GetCode(), s.GetEnhanced(), "")
		}
	}

	return p, nil
}

// worse orders the states by what is most worth knowing.
var worse = map[State]int{Delivered: 0, Relayed: 1, Underway: 2, Unknown: 3, Failed: 4}
