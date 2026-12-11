package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"

	"connectrpc.com/connect"
	cmv1 "github.com/saembit/concertmaster/gen/concertmaster/v1"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
	"github.com/spf13/cobra"
)

const waitPollInterval = time.Second

func newPerformCommand(g *globalFlags) *cobra.Command {
	var (
		project  string
		priority int32
		key      string
		isWait   bool
		params   map[string]string
	)
	cmd := &cobra.Command{
		Use:   "perform <score.yaml | registered-score>",
		Short: "Start a performance of a score file, or of a score registered with cm score apply",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := &cmv1.PerformRequest{Project: project, Priority: priority, IdempotencyKey: key, Params: params}
			if err := fillScore(req, args[0]); err != nil {
				return err
			}
			clients, err := g.clients()
			if err != nil {
				return err
			}
			resp, err := clients.Performances.Perform(cmd.Context(), connect.NewRequest(req))
			if err != nil {
				return explain(err)
			}
			perf := resp.Msg.Performance
			if isWait {
				perf, err = waitForEnd(cmd.Context(), clients.Performances, perf.Id, cmd)
				if err != nil {
					return err
				}
			}
			if g.isJSON {
				return printJSON(cmd.OutOrStdout(), perf)
			}
			if !isWait {
				cmd.Println(perf.Id)
				return nil
			}
			if err := printPerformanceDetail(cmd.OutOrStdout(), perf); err != nil {
				return err
			}
			if perf.State != cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED {
				return fmt.Errorf("performance %s ended %s", perf.Id, perfState(perf.State))
			}
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&project, "project", "default", "project name")
	flags.Int32Var(&priority, "priority", 0, "higher runs first")
	flags.StringVar(&key, "key", "", "idempotency key; the same key returns the first performance")
	flags.BoolVar(&isWait, "wait", false, "wait until the performance ends and print the result")
	flags.StringToStringVarP(&params, "param", "p", nil, "prompt values as name=value, read in prompts as {{ .Params.name }}; repeatable")
	return cmd
}

// waitForEnd polls until the performance reaches a terminal state, printing state changes to stderr
func waitForEnd(ctx context.Context, perfs cmv1connect.PerformanceServiceClient, id string, cmd *cobra.Command) (*cmv1.Performance, error) {
	lastState := ""
	ticker := time.NewTicker(waitPollInterval)
	defer ticker.Stop()
	for {
		resp, err := perfs.Get(ctx, connect.NewRequest(&cmv1.GetPerformanceRequest{Id: id}))
		if err != nil {
			return nil, explain(err)
		}
		perf := resp.Msg.Performance
		if state := perfState(perf.State); state != lastState {
			// Progress lines are best effort; a closed stderr shouldn't stop the wait
			cmd.PrintErrf("%s %s\n", id, state)
			lastState = state
		}
		if isTerminal(perf.State) {
			return perf, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func isTerminal(s cmv1.PerformanceState) bool {
	return s == cmv1.PerformanceState_PERFORMANCE_STATE_SUCCEEDED ||
		s == cmv1.PerformanceState_PERFORMANCE_STATE_FAILED ||
		s == cmv1.PerformanceState_PERFORMANCE_STATE_CANCELLED
}

// explain turns Connect errors into messages a person can act on
func explain(err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable:
		return errors.New("server unreachable; is `cm server` or `cm dev` running? (--server / CM_SERVER)")
	case connect.CodeUnauthenticated:
		return errors.New("server rejected the token (--token / CM_TOKEN)")
	default:
		return err
	}
}

// fillScore reads a score file, or names a registered score when no such file exists
func fillScore(req *cmv1.PerformRequest, arg string) error {
	source, err := os.ReadFile(arg) // #nosec G304 -- the operator names their own score file
	if err == nil {
		req.ScoreYaml = string(source)
		return nil
	}
	if errors.Is(err, os.ErrNotExist) && registeredName.MatchString(arg) {
		req.ScoreName = arg
		return nil
	}
	return fmt.Errorf("read score: %w", err)
}

// registeredName is what a registered score's name looks like, as opposed to a path
var registeredName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
