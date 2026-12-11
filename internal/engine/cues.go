package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/saembit/concertmaster/internal/score"
	"github.com/saembit/concertmaster/internal/store"
)

const (
	// webhookSecretBytes is the size of a score's generated webhook secret
	webhookSecretBytes = 32
	// maxCronCatchUp bounds how far back a cron cue looks for a missed fire
	maxCronCatchUp = 48 * time.Hour
)

var registryProjectPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ErrNoCues means a score was registered without any cue, so nothing would ever start it
var ErrNoCues = errors.New("engine: a registered score needs at least one cue; use cm perform to run one by hand")

// Register stores a score under a project so its cues can start it. Registering again replaces the
// score and keeps the webhook secret; a cron cue counts from the moment it is first registered
func (e *Engine) Register(ctx context.Context, project string, source []byte) (store.Registration, error) {
	if !registryProjectPattern.MatchString(project) {
		return store.Registration{}, &score.ValidationError{Problems: []string{fmt.Sprintf("project %q must match %s", project, registryProjectPattern)}}
	}
	plan, err := score.Compile(source)
	if err != nil {
		return store.Registration{}, err
	}
	if len(plan.Score.Cues) == 0 {
		return store.Registration{}, ErrNoCues
	}
	var reg store.Registration
	err = e.store.WithTx(ctx, func(tx store.Tx) error {
		now := e.clock.Now()
		if err := tx.PutScore(ctx, plan.Hash, plan.Score.Name, string(source), now); err != nil {
			return err
		}
		prevCues, err := registeredCues(ctx, tx, project, plan.Score.Name)
		if err != nil {
			return err
		}
		reg, err = registrationFor(ctx, tx, project, plan, string(source), now)
		if err != nil {
			return err
		}
		if err := tx.PutRegistration(ctx, reg); err != nil {
			return err
		}
		if err := startCronClocks(ctx, tx, reg, plan.Score.Cues, prevCues, now); err != nil {
			return err
		}
		return e.journal(ctx, tx, ActorOperator, "score", project+"/"+reg.Name, "score.registered", map[string]any{"hash": plan.Hash})
	})
	return reg, err
}

// registrationFor builds the row to store, keeping the secret of an earlier registration
func registrationFor(ctx context.Context, tx store.Tx, project string, plan score.Plan, source string, now time.Time) (store.Registration, error) {
	reg := store.Registration{Project: project, Name: plan.Score.Name, ScoreHash: plan.Hash, Source: source, CreatedAt: now, UpdatedAt: now}
	prev, err := tx.GetRegistration(ctx, project, plan.Score.Name)
	switch {
	case err == nil:
		reg.WebhookSecret, reg.CreatedAt = prev.WebhookSecret, prev.CreatedAt
		return reg, nil
	case !errors.Is(err, store.ErrNotFound):
		return reg, err
	}
	secret := make([]byte, webhookSecretBytes)
	if _, err := rand.Read(secret); err != nil {
		return reg, fmt.Errorf("generate webhook secret: %w", err)
	}
	reg.WebhookSecret = hex.EncodeToString(secret)
	return reg, nil
}

// startCronClocks makes a new or changed cron cue count from now, so registering never fires a
// backlog; a cue whose spec is unchanged from the previous registration keeps its clock
func startCronClocks(ctx context.Context, tx store.Tx, reg store.Registration, cues, prevCues []score.Cue, now time.Time) error {
	for i, c := range cues {
		if c.Kind() != score.CueCron {
			continue
		}
		isUnchanged := i < len(prevCues) && prevCues[i].Kind() == score.CueCron && prevCues[i].Cron == c.Cron
		if isUnchanged {
			continue
		}
		if err := tx.SetCueFiredAt(ctx, CueRef(reg, i), now); err != nil {
			return err
		}
	}
	return nil
}

// registeredCues returns the cues of the score registered now under project/name, none if unregistered
func registeredCues(ctx context.Context, tx store.Tx, project, name string) ([]score.Cue, error) {
	prev, err := tx.GetRegistration(ctx, project, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plan, err := score.Compile([]byte(prev.Source))
	if err != nil {
		// A source that no longer compiles counts as changed everywhere
		return nil, nil //nolint:nilerr
	}
	return plan.Score.Cues, nil
}

// CueRef names cue i of a registered score
func CueRef(reg store.Registration, i int) string {
	return fmt.Sprintf("%s/%s#%d", reg.Project, reg.Name, i)
}

// Registrations lists every registered score
func (e *Engine) Registrations(ctx context.Context) ([]store.Registration, error) {
	var regs []store.Registration
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		regs, err = tx.ListRegistrations(ctx)
		return err
	})
	return regs, err
}

// Registration returns one registered score
func (e *Engine) Registration(ctx context.Context, project, name string) (store.Registration, error) {
	var reg store.Registration
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		reg, err = tx.GetRegistration(ctx, project, name)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return reg, ErrNotFound
	}
	return reg, err
}

// Unregister removes a registered score; its performances stay
func (e *Engine) Unregister(ctx context.Context, project, name string) error {
	err := e.store.WithTx(ctx, func(tx store.Tx) error {
		if err := tx.DeleteRegistration(ctx, project, name); err != nil {
			return err
		}
		return e.journal(ctx, tx, ActorOperator, "score", project+"/"+name, "score.unregistered", nil)
	})
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

// CronFire is one cron cue that came due
type CronFire struct {
	Registration store.Registration
	Cue          score.Cue
	Ref          string
	// Previous is the clock before this claim, for ReleaseCron
	Previous time.Time
	// ScheduledAt is the newest due time; a backlog after downtime fires once, for this time
	ScheduledAt time.Time
}

// DueCrons claims every cron cue due at now and returns the ones to start. A cue whose previous
// performance is still going is skipped for this tick, so a slow nightly run never stacks up
func (e *Engine) DueCrons(ctx context.Context) ([]CronFire, error) {
	regs, err := e.Registrations(ctx)
	if err != nil {
		return nil, err
	}
	var fires []CronFire
	for _, reg := range regs {
		got, err := e.dueForRegistration(ctx, reg)
		if err != nil {
			e.log.Warn("cron check failed", "project", reg.Project, "score", reg.Name, "err", err)
			continue
		}
		fires = append(fires, got...)
	}
	return fires, nil
}

func (e *Engine) dueForRegistration(ctx context.Context, reg store.Registration) ([]CronFire, error) {
	plan, err := score.Compile([]byte(reg.Source))
	if err != nil {
		return nil, err
	}
	var fires []CronFire
	for i, c := range plan.Score.Cues {
		if c.Kind() != score.CueCron {
			continue
		}
		fire, isDue, err := e.claimCron(ctx, reg, c, i)
		if err != nil {
			return nil, err
		}
		if isDue {
			fires = append(fires, fire)
		}
	}
	return fires, nil
}

// claimCron advances the cue's clock when it is due and reports whether to start a performance
func (e *Engine) claimCron(ctx context.Context, reg store.Registration, c score.Cue, i int) (CronFire, bool, error) {
	schedule, err := score.ParseCron(c.Cron)
	if err != nil {
		return CronFire{}, false, err
	}
	ref := CueRef(reg, i)
	fire := CronFire{Registration: reg, Cue: c, Ref: ref}
	isDue := false
	err = e.store.WithTx(ctx, func(tx store.Tx) error {
		now := e.clock.Now()
		last, err := tx.CueFiredAt(ctx, ref)
		if err != nil {
			return err
		}
		fire.Previous = last
		// After long downtime only the newest due time matters, so skip the walk through the gap
		if floor := now.Add(-maxCronCatchUp); last.Before(floor) {
			last = floor
		}
		for next := schedule.Next(last); !next.IsZero() && !next.After(now); next = schedule.Next(next) {
			fire.ScheduledAt = next
		}
		if fire.ScheduledAt.IsZero() {
			return nil
		}
		if err := tx.SetCueFiredAt(ctx, ref, fire.ScheduledAt); err != nil {
			return err
		}
		active, err := tx.CountActiveByCue(ctx, ref)
		if err != nil {
			return err
		}
		if active > 0 {
			return e.journal(ctx, tx, ActorSystem, "score", ref, "cue.skipped", map[string]any{"reason": "previous run still going"})
		}
		isDue = true
		return nil
	})
	return fire, isDue, err
}

// ReleaseCron gives back a claimed tick whose performance never started, so the next check fires it
// again; a clock that moved on since the claim is left alone
func (e *Engine) ReleaseCron(ctx context.Context, fire CronFire) error {
	return e.store.WithTx(ctx, func(tx store.Tx) error {
		current, err := tx.CueFiredAt(ctx, fire.Ref)
		if err != nil || !current.Equal(fire.ScheduledAt) {
			return err
		}
		return tx.SetCueFiredAt(ctx, fire.Ref, fire.Previous)
	})
}
