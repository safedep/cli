package toolsetup

import (
	"context"

	"github.com/safedep/dry/log"

	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/toolcache"
)

const inventoryJobID = "user-inventory"

var vetAdapter = adapter{
	tool:     "vet",
	useCase:  "inventory",
	profiled: true,
	steps: []step{
		{
			plan: "run the first endpoint audit",
			run: func(ctx context.Context, s *Service) (bool, string, error) {
				return true, "", s.runSetup(ctx, "vet", s.auditArgs()...)
			},
		},
		{
			plan:        "add a daily job that runs the endpoint audit",
			record:      []string{"safedep:job", inventoryJobID},
			recordFirst: true,
			run: func(ctx context.Context, s *Service) (bool, string, error) {
				st, err := s.jobs.Install(ctx, s.inventoryJob())
				return err == nil, st.Next, err
			},
			undo: func(ctx context.Context, s *Service) error {
				st, err := s.jobs.Remove(ctx, inventoryJobID)
				if err == nil && st.Next != "" {
					log.Warnf("toolsetup: the scheduler still runs the daily audit job until the user runs %s", st.Next)
				}
				return err
			},
		},
	},
	status: vetStatus,
}

// vet reads its own cloud.profile key and SAFEDEP_PROFILE before the default
// profile, and a scheduler starts the job without the login shell. The flag
// keeps each audit on the tenant that setup signed in with.
func (s *Service) auditArgs() []string {
	args := []string{"endpoint", "audit"}
	if s.profile != "" {
		args = append(args, "--profile", s.profile)
	}
	return args
}

// The job names vet through the user link folder, so a vet update needs no
// change to the job.
func (s *Service) inventoryJob() schedule.Job {
	return schedule.Job{
		ID:          inventoryJobID,
		Description: "SafeDep endpoint inventory",
		Command:     append([]string{s.binary("vet")}, s.auditArgs()...),
	}
}

// setup status makes no network call, and vet doctor calls GitHub and SafeDep.
func vetStatus(ctx context.Context, s *Service, _ toolcache.Receipt) Status {
	st := Status{State: StateReady}
	job, err := s.jobs.Check(ctx, s.inventoryJob())
	switch {
	case err != nil:
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: err.Error(), Fix: repairCommand})
	case !job.Installed:
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: "the daily audit job is not in the " + job.Scheduler + " scheduler", Fix: repairCommand})
	case !job.Enabled:
		fix := repairCommand
		if job.Next != "" {
			fix = job.Next
		}
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: "the " + job.Scheduler + " scheduler does not run the daily audit job", Fix: fix})
	}
	return st
}
