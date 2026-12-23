package agents

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/ravenmk2/antspace/internal/modules/cloudcomputers"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/platform/workqueue"
	"github.com/ravenmk2/antspace/internal/sandboxcore"
)

// Give host startup a chance to restore the original container and writable layer.
// Zero denotes the single startup pass. Later events target one immutable instance.
const hostRecoveryGrace = 2 * time.Minute

type CloudRecovery struct {
	mu      sync.Mutex
	due     map[uint64]time.Time
	changed workqueue.Signal
}

func NewCloudRecovery() *CloudRecovery {
	return &CloudRecovery{due: make(map[uint64]time.Time), changed: make(workqueue.Signal, 1)}
}

func (r *CloudRecovery) Notify(instance uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.due[instance]; !exists {
		r.due[instance] = time.Now().Add(hostRecoveryGrace)
		r.changed.Notify()
	}
}

func (r *CloudRecovery) next(now time.Time) (uint64, time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var id uint64
	var due time.Time
	for k, t := range r.due {
		if due.IsZero() || t.Before(due) {
			id, due = k, t
		}
	}
	ready := !due.IsZero() && !now.Before(due)
	if ready {
		delete(r.due, id)
	}
	return id, due, ready
}

func (s *CloudService) RunCloudRecovery(ctx context.Context, report func(error)) {
	r := s.Recovery
	if r == nil {
		return
	}
	r.Notify(0)
	for ctx.Err() == nil {
		id, due, ready := r.next(time.Now())
		if ready {
			if err := s.RecoverExited(ctx, id); err != nil && ctx.Err() == nil {
				report(err)
			}
			continue
		}
		var timer <-chan time.Time
		if !due.IsZero() {
			timer = time.After(time.Until(due))
		}
		select {
		case <-ctx.Done():
			return
		case <-r.changed:
		case <-timer:
		}
	}
}

// RecoverExited never replays the command, file operation or request that observed the exit.
func (s *CloudService) RecoverExited(ctx context.Context, instance uint64) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	connection, err := s.Connection()
	if err != nil || connection == nil || connection.Endpoint == nil || connection.MaintenanceState != "normal" {
		return err
	}
	cfg, err := s.runtimeConnection(connection)
	if err != nil {
		return err
	}
	provider, err := s.openProvider(ctx, cfg)
	if err != nil {
		return err
	}
	var after uint64
	var failures []error
	const limit = 50
	for {
		var rows []CloudComputerRow
		err = s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, _ StateRepository, cr CloudRepository) error {
			var e error
			rows, e = cr.RecoveryComputers(cfg.BackendGeneration, instance, after, limit)
			return e
		})
		if err != nil {
			return err
		}
		for i := range rows {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			after = rows[i].ID
			if err = s.inspectExited(ctx, provider, &rows[i]); err != nil {
				failures = append(failures, err)
			}
		}
		if len(rows) < limit || instance != 0 {
			return errors.Join(failures...)
		}
	}
}

func (s *CloudService) inspectExited(ctx context.Context, p sandboxcore.Provider, candidate *CloudComputerRow) error {
	ref, err := s.resource(candidate)
	if err != nil {
		return err
	}
	observed, err := p.Inspect(ctx, ref)
	if err != nil || observed.State != "unhealthy" || observed.ExitedVolumeID == "" {
		return err
	}
	if observed.Ref != ref || candidate.VolumeID == nil || *candidate.VolumeID != observed.ExitedVolumeID {
		return &sandboxcore.Error{Code: "SANDBOX_OWNERSHIP_MISMATCH"}
	}
	return s.cloudBackground(ctx, func(_ identity.Tx, _ Repository, _ StateRepository, cr CloudRepository) error {
		v, e := cr.Computer(candidate.ID, true)
		if e != nil || v == nil || v.DeletedAt != nil || v.State != "ready" || v.InstanceID != candidate.InstanceID || v.StorageGeneration != candidate.StorageGeneration || v.VolumeState != "ready" || v.VolumeName == nil || v.VolumeID == nil || *v.VolumeID != observed.ExitedVolumeID {
			return e
		}
		c, e := s.Connection()
		if e != nil || c == nil || c.BackendGeneration != v.BackendGeneration || c.MaintenanceState != "normal" {
			return e
		}
		current, e := s.resource(v)
		if e != nil || current != ref {
			return e
		}
		activity, e := cr.CloudActivity(v.ID)
		if e != nil || activity.Terminals != 0 || checkMaintenanceActivity(activity) != nil {
			return e
		}
		repo := cr.Sandbox()
		old, e := repo.Instance(v.InstanceID, true)
		if e != nil || old == nil || old.State != "ready" || old.FinishedAt != nil || old.ExpiresAt != nil || old.BackendGeneration != v.BackendGeneration {
			return e
		}
		leases, e := repo.Leases(v.InstanceID)
		if e != nil || len(leases) > 0 {
			return e
		}
		busy, e := repo.Busy(v.InstanceID, nil)
		if e != nil || busy {
			return e
		}
		// Use the verified creation snapshot, including resolved network presets.
		op, e := repo.OperationByToken("create/" + ref.Ownership.CreationToken)
		if e != nil {
			return e
		}
		var original sandboxcore.CreateSpec
		if op == nil || op.InstanceID != v.InstanceID || op.Status != "completed" || json.Unmarshal(op.Intent, &original) != nil ||
			original.Ownership != ref.Ownership || original.BackendGeneration != ref.BackendGeneration ||
			original.Mount.Kind != "named_volume" || original.Mount.MountPath != "/data" || original.Mount.VolumeID != *v.VolumeID || original.Mount.VolumeName != *v.VolumeName ||
			sandboxcore.ValidateSnapshot(original.Config.Network) != nil {
			return integrity()
		}
		env := original.Config.Environment
		frozen := cloudcomputers.Environment{Image: env.Image, CPU: env.CPUMillicores, Memory: env.MemoryMiB, Network: original.Config.Network}
		_, e = s.queueCloudOperation(cr, c, v, "rebuild", "system", "system", nil, &frozen, time.Now().UTC().Truncate(time.Millisecond))
		return e
	})
}
