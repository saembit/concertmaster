package server

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/saembit/concertmaster/internal/score"
)

type scoreHandler struct{}

var _ cmv1connect.ScoreServiceHandler = scoreHandler{}

func (scoreHandler) Validate(_ context.Context, req *connect.Request[cmv1.ValidateScoreRequest]) (*connect.Response[cmv1.ValidateScoreResponse], error) {
	plan, err := score.Compile([]byte(req.Msg.ScoreYaml))
	var validation *score.ValidationError
	if errors.As(err, &validation) {
		return connect.NewResponse(&cmv1.ValidateScoreResponse{IsValid: false, Problems: validation.Problems}), nil
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&cmv1.ValidateScoreResponse{IsValid: true, ScoreHash: plan.Hash, Sections: plan.SectionNames()}), nil
}
