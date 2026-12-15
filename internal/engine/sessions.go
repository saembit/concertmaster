package engine

import (
	"context"
	"errors"
	"time"

	"github.com/saembit/concertmaster/internal/ids"
	"github.com/saembit/concertmaster/internal/rampdown"
	"github.com/saembit/concertmaster/internal/sector"
	"github.com/saembit/concertmaster/internal/store"
)

// sessionDeadline is the earliest of the session cap and what is left of the time quota. It is
// the deadline a session would have with no extra triggers, which is also what clearing a ramp
// down goes back to
func sessionDeadline(ctx context.Context, tx store.Tx, s sector.Sector, started, now time.Time) (rampdown.Trigger, error) {
	triggers := []rampdown.Trigger{{Kind: rampdown.TriggerSessionCap, At: started.Add(s.SessionCap)}}
	if allowance := s.TimeQuota.Allowance(); allowance > 0 {
		// The rolling window ends now, so the open session's own time so far counts as used
		used, err := tx.SessionTimeSince(ctx, s.Name, now.Add(-s.TimeQuota.Window()), now)
		if err != nil {
			return rampdown.Trigger{}, err
		}
		triggers = append(triggers, rampdown.Trigger{Kind: rampdown.TriggerQuota, At: now.Add(allowance - used)})
	}
	earliest, _ := rampdown.Earliest(triggers)
	return earliest, nil
}

// OpenSession loads a sector: it opens a session with a deadline, or returns the one already open
// so logging in twice does not start a second session
func (e *Engine) OpenSession(ctx context.Context, name, actor string) (store.Session, error) {
	var out store.Session
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		open, err := tx.OpenSession(ctx, name)
		if err == nil {
			out = open
			return nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		out, err = e.openSession(ctx, tx, name, actor)
		return err
	})
	return out, mapNotFound(err)
}

func (e *Engine) openSession(ctx context.Context, tx store.Tx, name, actor string) (store.Session, error) {
	s, source, err := loadSector(ctx, tx, name)
	if err != nil {
		return store.Session{}, err
	}
	now := e.clock.Now()
	deadline, err := sessionDeadline(ctx, tx, s, now, now)
	if err != nil {
		return store.Session{}, err
	}
	if !deadline.At.After(now) {
		return store.Session{}, ErrQuotaExhausted
	}
	session := store.Session{
		ID: ids.New(ids.SessionPrefix), Sector: name, State: store.SessionRunning,
		Stage: s.Ladder.StageAt(now, deadline.At).String(), AgentState: rampdown.AgentUnknown,
		StartedAt: now, DeadlineAt: deadline.At, DeadlineReason: deadline.Kind, ConfigYAML: source,
	}
	if err := tx.InsertSession(ctx, session); err != nil {
		return store.Session{}, err
	}
	err = e.journal(ctx, tx, actor, kindSession, session.ID, "session.opened", map[string]any{
		"sector": name, "deadline": session.DeadlineAt, "reason": deadline.Kind, "stage": session.Stage,
	})
	return session, err
}

// GetSession reads one session
func (e *Engine) GetSession(ctx context.Context, id string) (store.Session, error) {
	var s store.Session
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		s, err = tx.GetSession(ctx, id)
		return err
	})
	return s, mapNotFound(err)
}

// ListSessions lists a sector's sessions, newest first
func (e *Engine) ListSessions(ctx context.Context, name string, limit int) ([]store.Session, error) {
	var out []store.Session
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		out, err = tx.ListSessions(ctx, name, limit)
		return err
	})
	return out, err
}

// EndSession ends a session early, like a student logging out
func (e *Engine) EndSession(ctx context.Context, id, reason, actor string) error {
	return mapNotFound(e.store.WithTx(ctx, func(tx store.Tx) error {
		s, err := tx.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if s.State == store.SessionEnded {
			return ErrSessionEnded
		}
		return e.endSession(ctx, tx, s, reason, actor)
	}))
}

func (e *Engine) endSession(ctx context.Context, tx store.Tx, s store.Session, reason, actor string) error {
	guard := store.SessionGuard{State: s.State, Stage: s.Stage}
	s.State, s.EndedAt, s.EndReason = store.SessionEnded, e.clock.Now(), reason
	if err := tx.UpdateSession(ctx, s, guard); err != nil {
		return err
	}
	return e.journal(ctx, tx, actor, kindSession, s.ID, "session.ended", map[string]any{"reason": reason})
}

// RecordHandoff stores the note an agent left while winding down
func (e *Engine) RecordHandoff(ctx context.Context, sessionID, agent, body, actor string) error {
	return mapNotFound(e.store.WithTx(ctx, func(tx store.Tx) error {
		s, err := tx.GetSession(ctx, sessionID)
		if err != nil {
			return err
		}
		if s.State == store.SessionEnded {
			return ErrSessionEnded
		}
		err = tx.PutHandoff(ctx, store.Handoff{Sector: s.Sector, SessionID: s.ID, Agent: agent, Body: body,
			CreatedAt: e.clock.Now()})
		if err != nil {
			return err
		}
		return e.journal(ctx, tx, actor, kindSession, s.ID, "session.handoff", map[string]any{"agent": agent})
	}))
}

// LatestHandoffs returns the notes from the sector's most recent session that left any, for the
// next session to pick up from
func (e *Engine) LatestHandoffs(ctx context.Context, name string) ([]store.Handoff, error) {
	var out []store.Handoff
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		out, err = tx.LatestHandoffs(ctx, name)
		return err
	})
	return out, err
}
