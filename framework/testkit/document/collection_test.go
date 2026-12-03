package document_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	"grad/framework/testkit/document"
	"grad/protocol"
)

func TestDocumentActionDefersExecution(t *testing.T) {
	docs := map[string][]string{"guide": {"first", "second"}}
	catalog := document.NewCollection(docs)
	docs["guide"][0] = "changed externally"

	registration := catalog.Registration()
	require.Equal(t, document.Resource, registration.Resource)
	require.Equal(t, document.Action, registration.Action)
	prepared, err := registration.Handler.Prepare(t.Context(), gateway.ActionRequest{
		Request: protocol.AccessRequest{Payload: json.RawMessage(`{"documentId":"guide","rowCount":1}`)},
	})
	require.NoError(t, err)
	assert.JSONEq(t, `"guide"`, string(prepared.Facts["documentId"]))
	assert.JSONEq(t, `1`, string(prepared.Facts["rowCount"]))
	assert.Zero(t, catalog.Executions())

	reply, err := prepared.Execute(t.Context(), gateway.ActionExecution{})
	require.NoError(t, err)
	assert.JSONEq(t, `["first"]`, string(reply.Payload))
	assert.EqualValues(t, 1, catalog.Executions())
}
