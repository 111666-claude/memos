package api

import (
	"context"

	"connectrpc.com/connect"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/server/auth"
)

// AnswerMemoQuestion exposes the streaming QA handler over the Connect
// protocol. The gRPC-shaped APIService method is adapted to Connect's
// ServerStream via connectQAStreamAdapter.
//
// The shared Connect auth interceptor only enforces identity on unary calls
// (its WrapStreamingHandler is a pass-through, since this is the service's
// first streaming RPC), so the streaming wrapper authenticates the request
// itself and propagates the identity into the context the handler reads. The
// handler stays fail-closed: no valid identity means Unauthenticated.
func (s *ConnectServiceHandler) AnswerMemoQuestion(
	ctx context.Context,
	req *connect.Request[apipb.AnswerMemoQuestionRequest],
	stream *connect.ServerStream[apipb.AnswerMemoQuestionEvent],
) error {
	authenticator := auth.NewAuthenticator(s.Store, s.Secret)
	result := authenticator.Authenticate(ctx, req.Header().Get("Authorization"))
	if result == nil || getSSEClientUserID(result) == 0 {
		return convertGRPCError(status.Error(codes.Unauthenticated, "authentication required"))
	}
	authCtx := auth.ApplyToContext(ctx, result)

	adapter := &connectQAStreamAdapter{ServerStream: stream, ctx: authCtx}
	if err := s.APIService.AnswerMemoQuestion(req.Msg, adapter); err != nil {
		return convertGRPCError(err)
	}
	return nil
}

// connectQAStreamAdapter adapts a Connect server stream to the generated gRPC
// server-stream interface the APIService handler programs against. The QA
// handler only uses Context and Send; the metadata and raw message methods are
// no-ops required by the embedded grpc.ServerStream interface.
type connectQAStreamAdapter struct {
	*connect.ServerStream[apipb.AnswerMemoQuestionEvent]
	ctx context.Context
}

func (a *connectQAStreamAdapter) Context() context.Context { return a.ctx }

func (*connectQAStreamAdapter) SetHeader(metadata.MD) error  { return nil }
func (*connectQAStreamAdapter) SendHeader(metadata.MD) error { return nil }
func (*connectQAStreamAdapter) SetTrailer(metadata.MD)       {}

func (*connectQAStreamAdapter) SendMsg(any) error { return nil }
func (*connectQAStreamAdapter) RecvMsg(any) error { return nil }
