package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"

	"connectrpc.com/connect"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
)

// Tokens are the static bearer tokens accepted in M1; empty disables the check for that audience
type Tokens struct {
	Operator string
	Chair    string
}

// IsOpen reports whether either audience is unauthenticated
func (t Tokens) IsOpen() bool {
	return t.Operator == "" || t.Chair == ""
}

var errUnauthenticated = connect.NewError(connect.CodeUnauthenticated, errors.New("missing or invalid bearer token"))

// authInterceptor requires the chair token on ChairService and the operator token everywhere else
func authInterceptor(tokens Tokens) connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			want := tokens.Operator
			if strings.HasPrefix(req.Spec().Procedure, "/"+cmv1connect.ChairServiceName+"/") {
				want = tokens.Chair
			}
			if want == "" {
				return next(ctx, req)
			}
			got, isBearer := strings.CutPrefix(req.Header().Get("Authorization"), "Bearer ")
			if !isBearer || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
				return nil, errUnauthenticated
			}
			return next(ctx, req)
		}
	}
}
