// Package document exercises the framework with a small read-only document service.
package document

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"

	"grad/framework/gateway"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	Resource = "urn:grad:resource:archive:documents"
	Action   = "doc.read"
)

// Read describes the document and number of rows requested by an actor.
type Read struct {
	DocumentID string `json:"documentId"`
	RowCount   int    `json:"rowCount"`
}

// Collection is an immutable set of documents used to check the generic action
// boundary. Committed reads can be observed independently of gateway decisions.
type Collection struct {
	documents map[string][]string
	executed  atomic.Int64
}

func NewCollection(documents map[string][]string) *Collection {
	c := &Collection{documents: make(map[string][]string, len(documents))}
	for id, rows := range documents {
		c.documents[id] = slices.Clone(rows)
	}
	return c
}

func (c *Collection) Registration() gateway.ActionRegistration {
	return gateway.ActionRegistration{Resource: Resource, Action: Action, Handler: c}
}

func (c *Collection) Executions() int64 { return c.executed.Load() }

// Prepare binds document parameters to trusted facts and defers the read until
// the gateway has rechecked authorization inside its transaction.
func (c *Collection) Prepare(_ context.Context, req gateway.ActionRequest) (gateway.PreparedAction, error) {
	var read Read
	if err := protocol.DecodeStrictJSON(req.Request.Payload, &read); err != nil {
		return gateway.PreparedAction{}, err
	}
	if read.DocumentID == "" || read.RowCount <= 0 {
		return gateway.PreparedAction{}, registry.Reject(protocol.ErrCodeInvalidSchema)
	}
	documentID, _ := json.Marshal(read.DocumentID)
	rowCount, _ := json.Marshal(read.RowCount)
	return gateway.PreparedAction{
		Facts: map[string]json.RawMessage{"documentId": documentID, "rowCount": rowCount},
		Execute: func(_ context.Context, _ gateway.ActionExecution) (gateway.ActionResult, error) {
			rows, ok := c.documents[read.DocumentID]
			if !ok {
				return gateway.ActionResult{}, registry.Reject(registry.ErrCodeMissingDependency)
			}
			payload, err := json.Marshal(rows[:min(read.RowCount, len(rows))])
			if err != nil {
				return gateway.ActionResult{}, err
			}
			c.executed.Add(1)
			return gateway.ActionResult{ID: read.DocumentID, Payload: payload}, nil
		},
	}, nil
}
