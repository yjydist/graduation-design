package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"grad/protocol"
)

const (
	ChallengePath = "/v1/auth/challenges"
	ExecutePath   = "/v1/access/execute"
)

// GatewayExchange contains public correlation fields and timing for one HTTP
// exchange. Request and response bodies remain local to the observer.
type GatewayExchange struct {
	Method, Path                   string
	Started, Finished              time.Time
	Status                         int
	RequestID, Code                string
	ChallengeID, RequestHash       string
	DecisionID, QuoteID, OrderID   string
	TaskID, Action, IdempotencyKey string
	AmountMinor, OrderAmountMinor  int64
	OrderStatus                    string
	ContextError, ObservationError error
}

type gatewayObservationKey struct{}

// WithGatewayObservation scopes observation to requests made with ctx. The
// callback runs before the handler returns and may be called concurrently.
func WithGatewayObservation(ctx context.Context, observe func(GatewayExchange)) context.Context {
	return context.WithValue(ctx, gatewayObservationKey{}, observe)
}

// GatewayObserver instruments an HTTP handler. It forwards response writes
// immediately and captures at most the protocol body limit for correlation.
func GatewayObserver(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		observe, _ := request.Context().Value(gatewayObservationKey{}).(func(GatewayExchange))
		if observe == nil {
			next.ServeHTTP(writer, request)
			return
		}

		exchange := GatewayExchange{Method: request.Method, Path: request.URL.Path, Started: time.Now()}
		if exchange.Path == ExecutePath && request.Body != nil {
			exchange.readExecuteRequest(request)
		}
		response := &observedResponse{ResponseWriter: writer}
		next.ServeHTTP(response, request)
		exchange.Status = response.status
		if exchange.Status == 0 {
			exchange.Status = http.StatusOK
		}
		exchange.Finished = time.Now()
		exchange.ContextError = request.Context().Err()
		exchange.RequestID = writer.Header().Get("X-Request-Id")
		exchange.readReply(response.body.Bytes())
		observe(exchange)
	})
}

func (exchange *GatewayExchange) readExecuteRequest(request *http.Request) {
	original := request.Body
	raw, err := io.ReadAll(io.LimitReader(original, protocol.MaxJSONBytes+1))
	request.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), original), original}
	if err != nil || len(raw) > protocol.MaxJSONBytes {
		exchange.ObservationError = errors.New("could not capture gateway execute request")
		return
	}
	var input struct {
		ChallengeID string                 `json:"challengeId"`
		Request     protocol.AccessRequest `json:"request"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		exchange.ObservationError = errors.New("could not decode gateway execute request")
		return
	}
	exchange.ChallengeID = input.ChallengeID
	exchange.TaskID = input.Request.TaskID
	exchange.Action = input.Request.Action
	exchange.IdempotencyKey = input.Request.IdempotencyKey
	exchange.AmountMinor = input.Request.AmountMinor
	if input.Request.SchemaVersion != "" {
		hash, err := input.Request.Hash(false)
		if err != nil {
			exchange.ObservationError = errors.New("could not hash gateway execute request")
		}
		exchange.RequestHash = hash
	}
}

func (exchange *GatewayExchange) readReply(raw []byte) {
	if exchange.Path != ChallengePath && exchange.Path != ExecutePath {
		return
	}
	var reply struct {
		protocol.ExecuteResponse
		RequestID   string `json:"requestId"`
		ChallengeID string `json:"challengeId"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		exchange.ObservationError = errors.Join(exchange.ObservationError, fmt.Errorf("decode gateway response for HTTP %d", exchange.Status))
		return
	}
	if reply.RequestID != "" {
		exchange.RequestID = reply.RequestID
	}
	if reply.ChallengeID != "" {
		exchange.ChallengeID = reply.ChallengeID
	}
	exchange.DecisionID, exchange.Code = reply.DecisionID, reply.Code
	if reply.Quote != nil {
		exchange.QuoteID = reply.Quote.QuoteID
	}
	if reply.Order != nil {
		exchange.QuoteID, exchange.OrderID = reply.Order.QuoteID, reply.Order.OrderID
		exchange.OrderAmountMinor, exchange.OrderStatus = reply.Order.TotalAmountMinor, reply.Order.Status
	}
}

type observedResponse struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (response *observedResponse) Unwrap() http.ResponseWriter {
	return response.ResponseWriter
}

func (response *observedResponse) WriteHeader(status int) {
	if response.status == 0 && status >= 200 {
		response.status = status
	}
	response.ResponseWriter.WriteHeader(status)
}

func (response *observedResponse) Write(raw []byte) (int, error) {
	if response.status == 0 {
		response.status = http.StatusOK
	}
	count, err := response.ResponseWriter.Write(raw)
	limit := protocol.MaxJSONBytes + 1 - response.body.Len()
	response.body.Write(raw[:min(count, limit)])
	return count, err
}
