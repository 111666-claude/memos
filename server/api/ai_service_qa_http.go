package api

import (
	"context"
	"io"
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/server/auth"
)

// qaStreamMarshaler renders stream events as newline-delimited JSON with default
// values emitted, matching the gateway marshaler the REST surface uses.
var qaStreamMarshaler = protojson.MarshalOptions{EmitDefaultValues: true}

// ServeAnswerMemoQuestionHTTP serves POST /api/ai:answerMemoQuestion as a
// newline-delimited JSON stream of AnswerMemoQuestionEvent frames.
//
// The proto binding exists for grpc-gateway, but the in-process
// RegisterAIServiceHandlerServer transport cannot host server-streaming RPCs
// (its generated stub answers Unimplemented). The Connect transport serves the
// same RPC natively at /memos.api.AIService/AnswerMemoQuestion; this raw route
// gives plain HTTP clients and the REST binding a working streaming endpoint,
// following the same precedent as /api/sse. Authentication uses the bearer
// token the same way the SSE route does; the service handler enforces the
// per-user rate limit and every authorization rule.
func (s *APIService) ServeAnswerMemoQuestionHTTP(w http.ResponseWriter, r *http.Request) {
	authenticator := auth.NewAuthenticator(s.Store, s.Secret)
	result := authenticator.Authenticate(r.Context(), r.Header.Get("Authorization"))
	if result == nil || getSSEClientUserID(result) == 0 {
		writeGatewayStatusError(w, status.Error(codes.Unauthenticated, "authentication required"))
		return
	}
	ctx := auth.ApplyToContext(r.Context(), result)
	r = r.WithContext(ctx)
	r.Body = http.MaxBytesReader(w, r.Body, maxGeneralRequestBytes)

	req := &apipb.AnswerMemoQuestionRequest{}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeGatewayStatusError(w, status.Errorf(codes.InvalidArgument, "failed to read request body: %v", err))
		return
	}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(body, req); err != nil {
		writeGatewayStatusError(w, status.Errorf(codes.InvalidArgument, "invalid request body: %v", err))
		return
	}

	var flusher http.Flusher
	if f, ok := w.(http.Flusher); ok {
		flusher = f
	}
	adapter := &qaHTTPStreamAdapter{w: w, flusher: flusher, ctx: ctx}

	if err := s.AnswerMemoQuestion(req, adapter); err != nil {
		if !adapter.wroteHeader {
			// Nothing streamed yet: return the gRPC status as a normal JSON error.
			writeGatewayStatusError(w, err)
			return
		}
		// The response stream is already open; surface the terminal status as a
		// final NDJSON error frame and end the stream.
		if data, marshalErr := qaStreamMarshaler.Marshal(status.Convert(err).Proto()); marshalErr == nil {
			_, _ = w.Write(append(data, '\n'))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// qaHTTPStreamAdapter adapts the HTTP response writer to the generated
// gRPC server-stream interface the AnswerMemoQuestion handler programs against.
type qaHTTPStreamAdapter struct {
	w           http.ResponseWriter
	flusher     http.Flusher
	ctx         context.Context
	wroteHeader bool
}

func (a *qaHTTPStreamAdapter) Send(event *apipb.AnswerMemoQuestionEvent) error {
	if !a.wroteHeader {
		a.wroteHeader = true
		a.w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		a.w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		a.w.Header().Set("X-Accel-Buffering", "no")
		a.w.WriteHeader(http.StatusOK)
	}
	data, err := qaStreamMarshaler.Marshal(event)
	if err != nil {
		return err
	}
	if _, err := a.w.Write(append(data, '\n')); err != nil {
		return err
	}
	if a.flusher != nil {
		a.flusher.Flush()
	}
	return nil
}

func (a *qaHTTPStreamAdapter) Context() context.Context { return a.ctx }

func (*qaHTTPStreamAdapter) SetHeader(metadata.MD) error  { return nil }
func (*qaHTTPStreamAdapter) SendHeader(metadata.MD) error { return nil }
func (*qaHTTPStreamAdapter) SetTrailer(metadata.MD)       {}
func (*qaHTTPStreamAdapter) SendMsg(any) error            { return nil }
func (*qaHTTPStreamAdapter) RecvMsg(any) error            { return nil }
