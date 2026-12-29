// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package admin

import (
	"context"

	"github.com/croessner/syncbinder/internal/groupware"
)

// Message is one about an event that arrived by mail.
type Message struct {
	Account       string `json:"account"`
	MessageID     string `json:"message_id,omitzero"`
	From          string `json:"from,omitzero"`
	Authenticated bool   `json:"authenticated,omitzero"`
	Calendar      string `json:"calendar"`
}

// Outcome is what became of it.
type Outcome struct {
	Result string `json:"result"`
	Reason string `json:"reason,omitzero"`
}

// Receive enters what a message says into the calendar of its recipient.
func (a *Admin) Receive(ctx context.Context, tenant string, m Message) (*Outcome, error) {
	t, err := a.tenant(tenant)
	if err != nil {
		return nil, err
	}

	if m.Account == "" || m.Calendar == "" {
		return nil, wrong("account and calendar are needed")
	}

	o, err := a.Service.Receive(ctx, t, groupware.Letter{Account: m.Account, MessageID: m.MessageID, From: m.From, Authenticated: m.Authenticated, Calendar: m.Calendar})
	if err != nil {
		return nil, err
	}

	a.Log.Info("message about an event", "tenant", tenant, "message_id", m.MessageID, "authenticated", m.Authenticated, "result", o.Result, "reason", o.Reason)

	return &Outcome{o.Result, o.Reason}, nil
}
