package engine

import (
	"context"
	"errors"

	"github.com/saembit/concertmaster/internal/rampdown"
	"github.com/saembit/concertmaster/internal/sector"
	"github.com/saembit/concertmaster/internal/store"
)

// SweepRampdown moves every open session to the stage its deadline puts it in, journaling each
// change once, and ends sessions that reach the kill stage. It reports how many sessions changed
func (e *Engine) SweepRampdown(ctx context.Context) (int, error) {
	var active []store.Session
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		active, err = tx.ActiveSessions(ctx)
		return err
	})
	if err != nil {
		return 0, err
	}
	changed := 0
	var failures []error
	for _, s := range active {
		isChanged, err := e.advanceSession(ctx, s.ID)
		// Another writer moved the session first; the next sweep looks again
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		// One broken session must not stop every later one from ramping down
		if err != nil {
			e.log.Error("ramp down failed for session", "session", s.ID, "sector", s.Sector, "err", err)
			failures = append(failures, err)
			continue
		}
		if isChanged {
			changed++
		}
	}
	return changed, errors.Join(failures...)
}

func (e *Engine) advanceSession(ctx context.Context, id string) (bool, error) {
	isChanged := false
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		s, err := tx.GetSession(ctx, id)
		if err != nil || s.State == store.SessionEnded {
			return err
		}
		cfg, err := sessionConfig(s)
		if err != nil {
			return err
		}
		isChanged, err = e.moveToStage(ctx, tx, s, cfg.Ladder, ActorSystem)
		return err
	})
	return isChanged, err
}

// moveToStage brings a session to the stage its deadline puts it in. Stages only move forward
// here; ClearRampdown is the one path that moves a session back
func (e *Engine) moveToStage(ctx context.Context, tx store.Tx, s store.Session, ladder rampdown.Ladder, actor string) (bool, error) {
	current, err := rampdown.ParseStage(s.Stage)
	if err != nil {
		return false, err
	}
	target := ladder.StageAt(e.clock.Now(), s.DeadlineAt)
	// A session marked kill that is somehow still running gets ended, rather than staying stuck
	if target == rampdown.StageKill && current == rampdown.StageKill {
		return true, e.endSession(ctx, tx, s, s.DeadlineReason, actor)
	}
	if target <= current {
		return false, nil
	}
	guard := store.SessionGuard{State: s.State, Stage: s.Stage}
	s.Stage = target.String()
	if err := tx.UpdateSession(ctx, s, guard); err != nil {
		return false, err
	}
	err = e.journal(ctx, tx, actor, kindSession, s.ID, "session."+s.Stage, map[string]any{
		"sector": s.Sector, "deadline": s.DeadlineAt, "reason": s.DeadlineReason,
	})
	if err != nil {
		return false, err
	}
	if target == rampdown.StageKill {
		return true, e.endSession(ctx, tx, s, s.DeadlineReason, actor)
	}
	return true, nil
}

// TightenDeadline applies a trigger to the sector's open session, like an admin ramp down, a
// booking or memory pressure. The deadline only moves earlier, and the session jumps to the stage
// the new deadline puts it in
func (e *Engine) TightenDeadline(ctx context.Context, name string, t rampdown.Trigger, actor string) (store.Session, error) {
	var out store.Session
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		s, cfg, err := openWithConfig(ctx, tx, name)
		if err != nil {
			return err
		}
		current := rampdown.Trigger{Kind: s.DeadlineReason, At: s.DeadlineAt}
		next := rampdown.Tighten(current, t)
		if next != current {
			guard := store.SessionGuard{State: s.State, Stage: s.Stage}
			s.DeadlineAt, s.DeadlineReason = next.At, next.Kind
			if err := tx.UpdateSession(ctx, s, guard); err != nil {
				return err
			}
			err = e.journal(ctx, tx, actor, kindSession, s.ID, "session.deadline",
				map[string]any{"deadline": next.At, "reason": next.Kind})
			if err != nil {
				return err
			}
		}
		if _, err := e.moveToStage(ctx, tx, s, cfg.Ladder, actor); err != nil {
			return err
		}
		out, err = tx.GetSession(ctx, s.ID)
		return err
	})
	return out, mapNotFound(err)
}

// ClearRampdown calls off extra triggers on the sector's open session: its deadline goes back to
// what the session cap and time quota allow, and its stage to what that deadline puts it in
func (e *Engine) ClearRampdown(ctx context.Context, name, actor string) (store.Session, error) {
	var out store.Session
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		s, cfg, err := openWithConfig(ctx, tx, name)
		if err != nil {
			return err
		}
		now := e.clock.Now()
		deadline, err := sessionDeadline(ctx, tx, cfg, s.StartedAt, now)
		if err != nil {
			return err
		}
		guard := store.SessionGuard{State: s.State, Stage: s.Stage}
		s.DeadlineAt, s.DeadlineReason = deadline.At, deadline.Kind
		s.Stage = cfg.Ladder.StageAt(now, deadline.At).String()
		if err := tx.UpdateSession(ctx, s, guard); err != nil {
			return err
		}
		out = s
		err = e.journal(ctx, tx, actor, kindSession, s.ID, "session.cleared",
			map[string]any{"deadline": deadline.At, "reason": deadline.Kind, "stage": s.Stage})
		if err != nil || s.Stage != rampdown.StageKill.String() {
			return err
		}
		if err := e.endSession(ctx, tx, s, deadline.Kind, actor); err != nil {
			return err
		}
		out, err = tx.GetSession(ctx, s.ID)
		return err
	})
	return out, mapNotFound(err)
}

// openWithConfig is the sector's open session with the config it opened with
func openWithConfig(ctx context.Context, tx store.Tx, name string) (store.Session, sector.Sector, error) {
	s, err := tx.OpenSession(ctx, name)
	if err != nil {
		return store.Session{}, sector.Sector{}, err
	}
	cfg, err := sessionConfig(s)
	return s, cfg, err
}
