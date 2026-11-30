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

package validate

import (
	"context"
	"errors"
	"fmt"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
)

// Interceptor is a connect-go v1 [connect.Interceptor] that ensures that RPC
// request messages match the constraints expressed in their Protobuf schemas.
// It does not validate response messages unless the [WithValidateResponses]
// option is specified. For connect-go v2, use [NewServerInterceptor] or
// [NewClientInterceptor] instead.
//
// By default, Interceptors use a validator that lazily compiles constraints
// and works with any Protobuf message. This is a simple, widely-applicable
// configuration: after compiling and caching the constraints for a Protobuf
// message type once, validation is very efficient. To customize the validator,
// use [WithValidator] and [protovalidate.ValidatorOption].
//
// Invalid request messages short-circuit with [connect.CodeInvalidArgument].
// Invalid response messages short-circuit with [connect.CodeInternal]. Both
// errors carry a [detailed representation of the error] as a
// [connect.ErrorDetail] unless [WithoutErrorDetails] is set.
//
// Any other validator failure short-circuits with [connect.CodeInternal],
// without details. Its message is the error text unless
// [WithoutValidatorErrorMessage] is set.
//
// This interceptor is primarily intended for use on handlers. Client-side use
// is possible, but discouraged unless the client always has an up-to-date
// schema.
//
// [detailed representation of the error]: https://pkg.go.dev/buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate#Violations
type Interceptor struct {
	config *config
}

// NewInterceptor builds a connect-go v1 Interceptor. The default configuration
// is appropriate for most use cases.
func NewInterceptor(opts ...Option) *Interceptor {
	return &Interceptor{config: newConfig(opts)}
}

// WrapUnary implements connect.Interceptor.
func (i *Interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if err := i.validateRequest(req.Any()); err != nil {
			return nil, err
		}
		response, err := next(ctx, req)
		if err != nil {
			return response, err
		}
		if err := i.validateResponse(response.Any()); err != nil {
			return response, err
		}
		return response, nil
	}
}

// WrapStreamingClient implements connect.Interceptor.
func (i *Interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		return &streamingClientInterceptor{
			StreamingClientConn: next(ctx, spec),
			interceptor:         i,
		}
	}
}

// WrapStreamingHandler implements connect.Interceptor.
func (i *Interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		return next(ctx, &streamingHandlerInterceptor{
			StreamingHandlerConn: conn,
			interceptor:          i,
		})
	}
}

func (i *Interceptor) validateRequest(msg any) error {
	return i.validate(msg, connect.CodeInvalidArgument)
}

func (i *Interceptor) validateResponse(msg any) error {
	if !i.config.validateResponses {
		return nil
	}
	return i.validate(msg, connect.CodeInternal)
}

func (i *Interceptor) validate(msg any, code connect.Code) error {
	if msg == nil {
		return nil
	}
	protoMsg, ok := msg.(proto.Message)
	if !ok {
		err := fmt.Errorf("expected proto.Message, got %T", msg)
		if i.config.noValidatorErrorMessage {
			return connect.NewError(connect.CodeInternal, hiddenError{cause: err})
		}
		return connect.NewError(connect.CodeInternal, err)
	}
	err := i.config.validator.Validate(protoMsg)
	if err == nil {
		return nil
	}
	var validationErr *protovalidate.ValidationError
	if !errors.As(err, &validationErr) {
		// Compilation and runtime errors come from the rules, not the message.
		if i.config.noValidatorErrorMessage {
			return connect.NewError(connect.CodeInternal, hiddenError{cause: err})
		}
		return connect.NewError(connect.CodeInternal, err)
	}
	connectErr := connect.NewError(code, err)
	if !i.config.noErrorDetails {
		if detail, err := connect.NewErrorDetail(validationErr.ToProto()); err == nil {
			connectErr.AddDetail(detail)
		}
	}
	return connectErr
}

// hiddenError carries a generic message while keeping the cause reachable
// through [errors.Unwrap], because connect-go v1 uses the wrapped error's text
// as the message.
type hiddenError struct {
	cause error
}

func (hiddenError) Error() string { return validatorFailureMessage }

func (e hiddenError) Unwrap() error { return e.cause }

type streamingClientInterceptor struct {
	connect.StreamingClientConn

	interceptor *Interceptor
}

func (s *streamingClientInterceptor) Send(msg any) error {
	if err := s.interceptor.validateRequest(msg); err != nil {
		return err
	}
	return s.StreamingClientConn.Send(msg)
}

func (s *streamingClientInterceptor) Receive(msg any) error {
	if err := s.StreamingClientConn.Receive(msg); err != nil {
		return err
	}
	return s.interceptor.validateResponse(msg)
}

type streamingHandlerInterceptor struct {
	connect.StreamingHandlerConn

	interceptor *Interceptor
}

func (s *streamingHandlerInterceptor) Send(msg any) error {
	if err := s.interceptor.validateResponse(msg); err != nil {
		return err
	}
	return s.StreamingHandlerConn.Send(msg)
}

func (s *streamingHandlerInterceptor) Receive(msg any) error {
	if err := s.StreamingHandlerConn.Receive(msg); err != nil {
		return err
	}
	return s.interceptor.validateRequest(msg)
}
