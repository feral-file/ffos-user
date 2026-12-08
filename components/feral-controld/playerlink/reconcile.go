package playerlink

import (
	"context"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
)

// Reconciler observes runtime instances, never page documents. It restores only
// device-owned intent; the host restores its playlist before exposing its socket.
// Artwork navigations and occurrence changes must not trigger these callbacks.
type Reconciler struct {
	Source interface {
		Watch(context.Context, func(SnapshotDelivery)) error
	}
	Logger     *zap.Logger
	steps      []func(context.Context)
	generation atomic.Uint64
	hook       func()
	presented  func()
	cohort     func()
}

func (r *Reconciler) RegisterReconciler(_ string, fn func(context.Context)) {
	r.steps = append(r.steps, fn)
}
func (r *Reconciler) Generation() uint64          { return r.generation.Load() }
func (r *Reconciler) SetGenerationHook(fn func()) { r.hook = fn }

// SetPresentedHook registers fn to run when the work on screen changes within
// one host instance. It is observe-only (status publishing), deliberately not a
// reconcile step: steps restore device intent and must stay instance-scoped.
// Set it before Run; fn runs on the Run goroutine and must not block.
//
// Why it exists: status reports the presented work, and the reply to Next
// arrives before the host has presented the new one. Without this signal a
// controller keeps showing the outgoing work until the next status tick.
// A new instance does not fire it; the reconcile steps already cover that.
func (r *Reconciler) SetPresentedHook(fn func()) { r.presented = fn }

// SetScheduleHook registers fn to run when the host reports that it executed a
// schedule: a displayAt cohort switch or a scheduled cast. The host owns that
// clock and switches to the items as it holds them; controld owns series
// expansion, so this is its signal to resolve the newly due items
// (feral-file/ffos-user#558). Same contract as SetPresentedHook: set before
// Run, must not block.
//
// The execution is reported while the outgoing work can still be on screen, and
// a refresh refuses to act then. So fn runs once more when the new cast owns
// the screen.
func (r *Reconciler) SetScheduleHook(fn func()) { r.cohort = fn }

func (r *Reconciler) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	updates := make(chan SnapshotDelivery, 1)
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			err := r.Source.Watch(ctx, func(d SnapshotDelivery) {
				select {
				case updates <- d:
				default:
					select {
					case <-updates:
					default:
					}
					select {
					case updates <- d:
					default:
					}
				}
			})
			if ctx.Err() != nil {
				return
			}
			r.Logger.Debug("Native player watch reconnecting", zap.Error(err))
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
	instance, presented, executed := "", "", ""
	awaitingCast := false
	for {
		select {
		case <-ctx.Done():
			return
		case d := <-updates:
			if d.Snapshot.Validate() != nil {
				continue
			}
			// Compared across instances: a restarted host that crossed a
			// boundary while down reports a new execution.
			owned := snapshotPresentsCast(d.Snapshot)
			fire := awaitingCast && owned
			if o := d.Snapshot.ScheduleOutcome; o != nil && o.ID != executed {
				executed = o.ID
				awaitingCast, fire = true, true
			}
			if owned {
				awaitingCast = false
			}
			if fire && r.cohort != nil {
				r.cohort()
			}
			was := presented
			presented = ""
			if d.Snapshot.Presented != nil {
				presented = d.Snapshot.Presented.ID
			}
			if d.Snapshot.Instance == instance {
				if presented != was && r.presented != nil {
					r.presented()
				}
				continue
			}
			instance = d.Snapshot.Instance
			r.generation.Add(1)
			if r.hook != nil {
				r.hook()
			}
			for _, step := range r.steps {
				if ctx.Err() != nil {
					return
				}
				step(ctx)
			}
		}
	}
}

// PresentsCast reports whether the screen belongs to the cast at generation.
// presentedGeneration is nil when nothing is presented, which counts only while
// the cast waits for its source. owns is the host's own answer; older hosts
// omit it, and the conservative generation check stands in.
func PresentsCast(generation uint64, presentedGeneration *uint64, owns *bool, awaitingSource bool) bool {
	if presentedGeneration == nil {
		return awaitingSource
	}
	if owns != nil {
		return *owns
	}
	return *presentedGeneration == generation
}

func snapshotPresentsCast(s Snapshot) bool {
	var presented *uint64
	if s.Presented != nil {
		presented = &s.Presented.Generation
	}
	return PresentsCast(s.Generation, presented, s.PresentedOwnsCast, s.Selected == nil && s.WaitingSource != nil)
}
