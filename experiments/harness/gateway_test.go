package harness

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGatewayObserverScopesCorrelationToEachRequest(t *testing.T) {
	handler := GatewayObserver(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("X-Request-Id", request.Header.Get("X-Test-Id"))
		writer.WriteHeader(http.StatusForbidden)
		fmt.Fprint(writer, `{"code":"DENIED","message":"private details"}`)
	}))

	for _, id := range []string{"first", "second"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			var exchange GatewayExchange
			ctx := WithGatewayObservation(t.Context(), func(observed GatewayExchange) {
				exchange = observed
			})
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, ExecutePath, strings.NewReader(`{"challengeId":"`+id+`"}`))
			request.Header.Set("X-Test-Id", id)
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, request)
			require.Equal(t, http.StatusForbidden, reply.Code)
			assert.Equal(t, id, exchange.ChallengeID)
			assert.Equal(t, id, exchange.RequestID)
			assert.Equal(t, "DENIED", exchange.Code)
			assert.NoError(t, exchange.ObservationError)
			assert.Contains(t, reply.Body.String(), "private details")
		})
	}
}
