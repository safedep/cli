package toolsetup

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/safedep/dry/log"

	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
)

const inventoryJobID = "user-inventory"

var vetAdapter = adapter{
	tool:    "vet",
	useCase: "inventory",
	steps: []step{
		{
			plan: "vet endpoint audit",
			run: func(ctx context.Context, s *Service) (bool, string, error) {
				return true, "", s.runSetup(ctx, "vet", "endpoint", "audit")
			},
		},
		{
			plan:   "add the daily job that runs vet endpoint audit",
			record: []string{"safedep:job", inventoryJobID},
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

// The job names vet through the user link folder, so a vet update needs no
// change to the job.
func (s *Service) inventoryJob() schedule.Job {
	return schedule.Job{
		ID:          inventoryJobID,
		Description: "SafeDep endpoint inventory",
		Command:     []string{s.binary("vet"), "endpoint", "audit"},
	}
}

type vetCheck struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

// vetStatus checks the daily job, then reads "vet doctor -o json". vet
// doctor exits 1 when a check fails and still prints the checks.
func vetStatus(ctx context.Context, s *Service) Status {
	st := Status{State: StateReady}
	job, err := s.jobs.Check(ctx, s.inventoryJob())
	switch {
	case err != nil:
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: err.Error(), Fix: repairCommand})
	case !job.Installed:
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: "the daily audit job is not in the " + job.Scheduler + " scheduler", Fix: repairCommand})
	case !job.Enabled:
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: "the " + job.Scheduler + " scheduler does not run the daily audit job", Fix: repairCommand})
	}

	res, err := s.run.Run(ctx, orchestrator.Command{Path: s.binary("vet"), Args: []string{"doctor", "-o", "json"}})
	var exitErr *orchestrator.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode == 1 {
		err = nil
	}
	var checks []vetCheck
	if err == nil {
		err = json.Unmarshal(res.Stdout, &checks)
	}
	if err != nil {
		st.add(StateBroken, Issue{Code: IssueToolStatusFailed, Detail: err.Error(), Fix: "vet doctor"})
		return st
	}
	for _, c := range checks {
		switch c.Status {
		case "fail":
			st.add(StateDegraded, Issue{Code: c.ID, Detail: c.Message, Fix: c.Fix})
		case "warn":
			st.Issues = append(st.Issues, Issue{Code: c.ID, Detail: c.Message, Fix: c.Fix})
		}
	}
	return st
}
