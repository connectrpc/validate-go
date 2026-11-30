// Copyright 2023-2026 The Connect Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package validate_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	validatepb "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"connectrpc.com/validate"
	"connectrpc.com/validate/internal/gen/connectv1/example/calculator/v1/calculatorv1connect"
	"connectrpc.com/validate/internal/gen/connectv1/example/user/v1/userv1connect"
	calculatorv1 "connectrpc.com/validate/internal/gen/example/calculator/v1"
	userv1 "connectrpc.com/validate/internal/gen/example/user/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestInterceptorUnaryV1(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		svc               func(context.Context, *connect.Request[userv1.CreateUserRequest]) (*connect.Response[userv1.CreateUserResponse], error)
		req               *userv1.CreateUserRequest
		validateResponses bool
		validator         protovalidate.Validator
		wantCode          connect.Code
		wantPath          string // field path, from error details
	}{
		{
			name: "valid",
			svc:  createUserV1,
			req: &userv1.CreateUserRequest{
				User: &userv1.User{Email: "someone@example.com"},
			},
		},
		{
			name: "invalid",
			req: &userv1.CreateUserRequest{
				User: &userv1.User{Email: "foo"},
			},
			wantCode: connect.CodeInvalidArgument,
			wantPath: "user.email",
		},
		{
			name: "underlying_error",
			svc:  createUserErrorV1,
			req: &userv1.CreateUserRequest{
				User: &userv1.User{Email: "someone@example.com"},
			},
			wantCode: connect.CodeInternal,
		},
		{
			name: "invalid_response",
			svc:  createUserInvalidResponseV1,
			req: &userv1.CreateUserRequest{
				User: &userv1.User{Email: "foo@foo.com"},
			},
			validateResponses: true,
			wantCode:          connect.CodeInternal,
			wantPath:          "user.email",
		},
		{
			name: "validator_error",
			svc:  createUserV1,
			req: &userv1.CreateUserRequest{
				User: &userv1.User{Email: "someone@example.com"},
			},
			validator: failingValidator{err: &protovalidate.RuntimeError{}},
			wantCode:  connect.CodeInternal,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var opts []validate.Option
			if test.validateResponses {
				opts = append(opts, validate.WithValidateResponses())
			}
			if test.validator != nil {
				opts = append(opts, validate.WithValidator(test.validator))
			}
			validator := validate.NewInterceptor(opts...)

			mux := http.NewServeMux()
			mux.Handle(userv1connect.UserServiceCreateUserProcedure, connect.NewUnaryHandler(
				userv1connect.UserServiceCreateUserProcedure,
				test.svc,
				connect.WithInterceptors(validator),
			))
			srv := startHTTPServerV1(t, mux)

			got, err := userv1connect.NewUserServiceClient(srv.Client(), srv.URL).
				CreateUser(t.Context(), connect.NewRequest(test.req))

			if test.wantCode > 0 {
				require.Error(t, err)
				var connectErr *connect.Error
				require.ErrorAs(t, err, &connectErr)
				assert.Equal(t, test.wantCode, connectErr.Code())
				if test.wantPath != "" {
					details := connectErr.Details()
					require.Len(t, details, 1)
					detail, err := details[0].Value()
					require.NoError(t, err)
					violations, ok := detail.(*validatepb.Violations)
					require.True(t, ok)
					require.Len(t, violations.Violations, 1)
					require.Equal(t, test.wantPath, protovalidate.FieldPathString(violations.Violations[0].GetField()))
				}
			} else {
				require.NoError(t, err)
				assert.NotZero(t, got.Msg)
			}
		})
	}
}

func TestInterceptorStreamingHandlerV1(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		svc               func(context.Context, *connect.BidiStream[calculatorv1.CumSumRequest, calculatorv1.CumSumResponse]) error
		req               *calculatorv1.CumSumRequest
		validateResponses bool
		wantCode          connect.Code
		wantPath          string // field path, from error details
	}{
		{
			name:     "invalid",
			svc:      cumSumSuccessV1,
			req:      &calculatorv1.CumSumRequest{Number: 0},
			wantCode: connect.CodeInvalidArgument,
			wantPath: "number",
		},
		{
			name: "valid",
			svc:  cumSumSuccessV1,
			req:  &calculatorv1.CumSumRequest{Number: 1},
		},
		{
			name:     "underlying_error",
			svc:      cumSumErrorV1,
			req:      &calculatorv1.CumSumRequest{Number: 1},
			wantCode: connect.CodeInternal,
		},
		{
			name:              "invalid_response",
			svc:               cumSumInvalidResponseV1,
			req:               &calculatorv1.CumSumRequest{Number: 1},
			validateResponses: true,
			wantCode:          connect.CodeInternal,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var opts []validate.Option
			if test.validateResponses {
				opts = append(opts, validate.WithValidateResponses())
			}
			validator := validate.NewInterceptor(opts...)

			mux := http.NewServeMux()
			mux.Handle(calculatorv1connect.CalculatorServiceCumSumProcedure, connect.NewBidiStreamHandler(
				calculatorv1connect.CalculatorServiceCumSumProcedure,
				test.svc,
				connect.WithInterceptors(validator),
			))
			srv := httptest.NewUnstartedServer(mux)
			srv.EnableHTTP2 = true
			srv.StartTLS()
			t.Cleanup(srv.Close)

			client := calculatorv1connect.NewCalculatorServiceClient(srv.Client(), srv.URL)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)
			stream := client.CumSum(ctx)
			t.Cleanup(func() {
				assert.NoError(t, stream.CloseResponse())
			})
			t.Cleanup(func() {
				assert.NoError(t, stream.CloseRequest())
			})

			err := stream.Send(test.req)
			require.NoError(t, err)
			time.Sleep(time.Second)
			got, err := stream.Receive()

			if test.wantCode > 0 {
				require.Error(t, err)
				var connectErr *connect.Error
				require.ErrorAs(t, err, &connectErr)
				assert.Equal(t, test.wantCode, connectErr.Code())
				if test.wantPath != "" {
					details := connectErr.Details()
					require.Len(t, details, 1)
					detail, err := details[0].Value()
					require.NoError(t, err)
					violations, ok := detail.(*validatepb.Violations)
					require.True(t, ok)
					require.Len(t, violations.Violations, 1)
					require.Equal(t, test.wantPath, protovalidate.FieldPathString(violations.Violations[0].GetField()))
				}
			} else {
				require.NoError(t, err)
				require.NotZero(t, got.Sum)
			}
		})
	}
}

func TestInterceptorStreamingClientV1(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		svc               func(context.Context, *connect.BidiStream[calculatorv1.CumSumRequest, calculatorv1.CumSumResponse]) error
		req               *calculatorv1.CumSumRequest
		validateResponses bool
		wantCode          connect.Code
		wantPath          string       // field path, from error details
		wantReceiveCode   connect.Code // code for error calling Receive()
	}{
		{
			name:     "invalid",
			svc:      cumSumSuccessV1,
			req:      &calculatorv1.CumSumRequest{Number: 0},
			wantCode: connect.CodeInvalidArgument,
			wantPath: "number",
		},
		{
			name: "valid",
			svc:  cumSumSuccessV1,
			req:  &calculatorv1.CumSumRequest{Number: 1},
		},
		{
			name:            "underlying_error",
			svc:             cumSumErrorV1,
			req:             &calculatorv1.CumSumRequest{Number: 1},
			wantReceiveCode: connect.CodeInternal,
		},
		{
			name:              "invalid_response",
			svc:               cumSumInvalidResponseV1,
			req:               &calculatorv1.CumSumRequest{Number: 1},
			validateResponses: true,
			wantReceiveCode:   connect.CodeInternal,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var opts []validate.Option
			if test.validateResponses {
				opts = append(opts, validate.WithValidateResponses())
			}
			validator := validate.NewInterceptor(opts...)

			mux := http.NewServeMux()
			mux.Handle(calculatorv1connect.CalculatorServiceCumSumProcedure, connect.NewBidiStreamHandler(
				calculatorv1connect.CalculatorServiceCumSumProcedure,
				test.svc,
			))
			srv := httptest.NewUnstartedServer(mux)
			srv.EnableHTTP2 = true
			srv.StartTLS()
			t.Cleanup(srv.Close)

			client := calculatorv1connect.NewCalculatorServiceClient(
				srv.Client(),
				srv.URL,
				connect.WithInterceptors(validator),
			)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)
			stream := client.CumSum(ctx)
			t.Cleanup(func() {
				assert.NoError(t, stream.CloseResponse())
			})
			t.Cleanup(func() {
				assert.NoError(t, stream.CloseRequest())
			})

			err := stream.Send(test.req)
			if test.wantCode > 0 {
				require.Error(t, err)
				var connectErr *connect.Error
				require.ErrorAs(t, err, &connectErr)
				t.Log(connectErr)
				assert.Equal(t, test.wantCode, connectErr.Code())
				if test.wantPath != "" {
					details := connectErr.Details()
					require.Len(t, details, 1)
					detail, err := details[0].Value()
					require.NoError(t, err)
					violations, ok := detail.(*validatepb.Violations)
					require.True(t, ok)
					require.Len(t, violations.Violations, 1)
					require.Equal(t, test.wantPath, protovalidate.FieldPathString(violations.Violations[0].GetField()))
				}
			} else {
				require.NoError(t, err)
				got, receiveErr := stream.Receive()
				if test.wantReceiveCode > 0 {
					require.Equal(t, test.wantReceiveCode, connect.CodeOf(receiveErr))
				} else {
					require.NoError(t, receiveErr)
					require.NotZero(t, got.Sum)
				}
			}
		})
	}
}

func TestWithValidatorV1(t *testing.T) {
	t.Parallel()
	validator, err := protovalidate.New(protovalidate.WithDisableLazy())
	require.NoError(t, err)
	interceptor := validate.NewInterceptor(validate.WithValidator(validator))
	require.NoError(t, err)

	mux := http.NewServeMux()
	mux.Handle(userv1connect.UserServiceCreateUserProcedure, connect.NewUnaryHandler(
		userv1connect.UserServiceCreateUserProcedure,
		createUserV1,
		connect.WithInterceptors(interceptor),
	))
	srv := startHTTPServerV1(t, mux)

	req := connect.NewRequest(&userv1.CreateUserRequest{
		User: &userv1.User{Email: "someone@example.com"},
	})
	_, err = userv1connect.NewUserServiceClient(srv.Client(), srv.URL).
		CreateUser(t.Context(), req)
	require.Error(t, err)
	require.Equal(t, connect.CodeInternal, connect.CodeOf(err))
}

func TestNonProtoMessageV1(t *testing.T) {
	t.Parallel()
	unary := validate.NewInterceptor().WrapUnary(func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
		return nil, errors.New("next called")
	})
	_, err := unary(t.Context(), connect.NewRequest(&struct{}{}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeInternal, connect.CodeOf(err))
}

func TestValidatorFailureV1(t *testing.T) {
	t.Parallel()
	const ruleText = "cel: broken rule detail"
	cause := errors.New(ruleText)
	failing := validate.WithValidator(failingValidator{err: cause})
	validReq := &userv1.CreateUserRequest{User: &userv1.User{Email: "someone@example.com"}}
	tests := []struct {
		name       string
		opts       []validate.Option
		wantHidden bool
	}{
		{
			name: "default",
			opts: []validate.Option{failing},
		},
		{
			name:       "without_validator_error_message",
			opts:       []validate.Option{failing, validate.WithoutValidatorErrorMessage()},
			wantHidden: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			check := func(t *testing.T, err error) {
				t.Helper()
				var connectErr *connect.Error
				require.ErrorAs(t, err, &connectErr)
				assert.Equal(t, connect.CodeInternal, connectErr.Code())
				assert.Empty(t, connectErr.Details())
				if test.wantHidden {
					assert.NotContains(t, connectErr.Message(), ruleText)
					assert.NotEmpty(t, connectErr.Message())
				} else {
					assert.Contains(t, connectErr.Message(), ruleText)
				}
			}
			interceptor := validate.NewInterceptor(test.opts...)
			t.Run("handler_unary", func(t *testing.T) {
				t.Parallel()
				mux := http.NewServeMux()
				mux.Handle(userv1connect.UserServiceCreateUserProcedure, connect.NewUnaryHandler(
					userv1connect.UserServiceCreateUserProcedure,
					createUserV1,
					connect.WithInterceptors(interceptor),
				))
				srv := startHTTPServerV1(t, mux)
				_, err := userv1connect.NewUserServiceClient(srv.Client(), srv.URL).
					CreateUser(t.Context(), connect.NewRequest(validReq))
				require.Error(t, err)
				check(t, err)
			})
			t.Run("handler_streaming", func(t *testing.T) {
				t.Parallel()
				handler := interceptor.WrapStreamingHandler(
					func(_ context.Context, conn connect.StreamingHandlerConn) error {
						return conn.Receive(validReq)
					},
				)
				err := handler(t.Context(), nopHandlerConnV1{})
				require.Error(t, err)
				check(t, err)
				require.ErrorIs(t, err, cause)
			})
			t.Run("client_streaming", func(t *testing.T) {
				t.Parallel()
				client := interceptor.WrapStreamingClient(
					func(context.Context, connect.Spec) connect.StreamingClientConn {
						return nopClientConnV1{}
					},
				)(t.Context(), connect.Spec{})
				err := client.Send(validReq)
				require.Error(t, err)
				check(t, err)
				require.ErrorIs(t, err, cause)
			})
			t.Run("unary_cause", func(t *testing.T) {
				t.Parallel()
				unary := interceptor.WrapUnary(func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
					return nil, errors.New("next called")
				})
				_, err := unary(t.Context(), connect.NewRequest(validReq))
				require.Error(t, err)
				check(t, err)
				require.ErrorIs(t, err, cause)
			})
		})
	}
}

func TestWithoutValidatorErrorMessageV1(t *testing.T) {
	t.Parallel()
	t.Run("non_proto_message", func(t *testing.T) {
		t.Parallel()
		unary := validate.NewInterceptor(validate.WithoutValidatorErrorMessage()).
			WrapUnary(func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
				return nil, errors.New("next called")
			})
		_, err := unary(t.Context(), connect.NewRequest(&struct{}{}))
		require.Error(t, err)
		var connectErr *connect.Error
		require.ErrorAs(t, err, &connectErr)
		assert.Equal(t, connect.CodeInternal, connectErr.Code())
		assert.NotContains(t, connectErr.Message(), "struct")
		assert.Error(t, errors.Unwrap(connectErr))
	})
	tests := []struct {
		name     string
		opts     []validate.Option
		svc      func(context.Context, *connect.Request[userv1.CreateUserRequest]) (*connect.Response[userv1.CreateUserResponse], error)
		req      *userv1.CreateUserRequest
		wantCode connect.Code
		wantPath string
	}{
		{
			name:     "invalid_request",
			svc:      createUserV1,
			req:      &userv1.CreateUserRequest{User: &userv1.User{Email: "nonsense"}},
			wantCode: connect.CodeInvalidArgument,
			wantPath: "user.email",
		},
		{
			name:     "invalid_response",
			opts:     []validate.Option{validate.WithValidateResponses()},
			svc:      createUserInvalidResponseV1,
			req:      &userv1.CreateUserRequest{User: &userv1.User{Email: "someone@example.com"}},
			wantCode: connect.CodeInternal,
			wantPath: "user.email",
		},
		{
			name:     "invalid_request_without_details",
			opts:     []validate.Option{validate.WithoutErrorDetails()},
			svc:      createUserV1,
			req:      &userv1.CreateUserRequest{User: &userv1.User{Email: "nonsense"}},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name:     "invalid_response_without_details",
			opts:     []validate.Option{validate.WithValidateResponses(), validate.WithoutErrorDetails()},
			svc:      createUserInvalidResponseV1,
			req:      &userv1.CreateUserRequest{User: &userv1.User{Email: "someone@example.com"}},
			wantCode: connect.CodeInternal,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			opts := append([]validate.Option{validate.WithoutValidatorErrorMessage()}, test.opts...)
			mux := http.NewServeMux()
			mux.Handle(userv1connect.UserServiceCreateUserProcedure, connect.NewUnaryHandler(
				userv1connect.UserServiceCreateUserProcedure,
				test.svc,
				connect.WithInterceptors(validate.NewInterceptor(opts...)),
			))
			srv := startHTTPServerV1(t, mux)
			_, err := userv1connect.NewUserServiceClient(srv.Client(), srv.URL).
				CreateUser(t.Context(), connect.NewRequest(test.req))
			require.Error(t, err)
			var connectErr *connect.Error
			require.ErrorAs(t, err, &connectErr)
			assert.Equal(t, test.wantCode, connectErr.Code())
			if test.wantPath == "" {
				assert.Empty(t, connectErr.Details())
				return
			}
			details := connectErr.Details()
			require.Len(t, details, 1)
			detail, err := details[0].Value()
			require.NoError(t, err)
			violations, ok := detail.(*validatepb.Violations)
			require.True(t, ok)
			require.Len(t, violations.Violations, 1)
			assert.Equal(t, test.wantPath, protovalidate.FieldPathString(violations.Violations[0].GetField()))
		})
	}
}

// nopHandlerConnV1 is a [connect.StreamingHandlerConn] whose Receive is a
// no-op.
type nopHandlerConnV1 struct {
	connect.StreamingHandlerConn
}

func (nopHandlerConnV1) Receive(any) error { return nil }

// nopClientConnV1 is a [connect.StreamingClientConn] whose Send is a no-op.
type nopClientConnV1 struct {
	connect.StreamingClientConn
}

func (nopClientConnV1) Send(any) error { return nil }

func startHTTPServerV1(tb testing.TB, h http.Handler) *httptest.Server {
	tb.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.Start()
	tb.Cleanup(srv.Close)
	return srv
}

func createUserV1(_ context.Context, req *connect.Request[userv1.CreateUserRequest]) (*connect.Response[userv1.CreateUserResponse], error) {
	return connect.NewResponse(&userv1.CreateUserResponse{User: req.Msg.User}), nil
}
func createUserErrorV1(_ context.Context, _ *connect.Request[userv1.CreateUserRequest]) (*connect.Response[userv1.CreateUserResponse], error) {
	return nil, connect.NewError(connect.CodeInternal, errors.New("oh no"))
}

func createUserInvalidResponseV1(_ context.Context, req *connect.Request[userv1.CreateUserRequest]) (*connect.Response[userv1.CreateUserResponse], error) {
	newUser := proto.CloneOf(req.Msg.User)
	newUser.Email = "nonsense"
	return connect.NewResponse(&userv1.CreateUserResponse{User: newUser}), nil
}

func cumSumSuccessV1(_ context.Context, stream *connect.BidiStream[calculatorv1.CumSumRequest, calculatorv1.CumSumResponse]) error {
	var sum int64
	for {
		req, err := stream.Receive()
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		sum += req.Number
		if err := stream.Send(&calculatorv1.CumSumResponse{Sum: sum}); err != nil {
			return err
		}
	}
}

func cumSumErrorV1(_ context.Context, _ *connect.BidiStream[calculatorv1.CumSumRequest, calculatorv1.CumSumResponse]) error {
	return connect.NewError(connect.CodeInternal, errors.New("boom"))
}

func cumSumInvalidResponseV1(_ context.Context, stream *connect.BidiStream[calculatorv1.CumSumRequest, calculatorv1.CumSumResponse]) error {
	var sum int64
	for {
		req, err := stream.Receive()
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		sum += req.Number
		if err := stream.Send(&calculatorv1.CumSumResponse{Sum: sum * -1}); err != nil {
			return err
		}
	}
}
