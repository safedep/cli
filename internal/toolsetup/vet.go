package toolsetup

import (
	"context"
	"os"
	"strings"

	"github.com/safedep/dry/log"

	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/toolcache"
)

const inventoryJobID = "user-inventory"

// CodeFolderMinVet is the first vet that scans code folders for the daily
// audit: it has --preset inventory and sends package sightings.
const CodeFolderMinVet = "2.0.0-alpha.20261217062514"

// endpointsURL is the page of SafeDep Cloud that lists the endpoints. The CLI
// does not know the SafeDep Cloud ID of this endpoint, so it links the list.
const endpointsURL = "https://app.safedep.io/endpoints"

var vetAdapter = adapter{
	tool:     "vet",
	useCase:  "inventory",
	profiled: true,
	steps: []step{
		{
			plan: "run an audit now",
			run: func(ctx context.Context, s *Service) (stepResult, error) {
				return stepResult{done: true}, s.runSetup(ctx, "vet", s.auditArgs()...)
			},
		},
		{
			plan:        "schedule a daily audit",
			record:      []string{"safedep:job", inventoryJobID},
			recordFirst: true,
			run:         installInventoryJob,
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

// The setup audit reads only the machine, so setup never waits for a scan of
// the code folders. The job starts once at the end of setup and scans them in
// the background.
func installInventoryJob(ctx context.Context, s *Service) (stepResult, error) {
	st, err := s.jobs.Install(ctx, s.inventoryJob())
	if err != nil {
		return stepResult{}, err
	}
	res := stepResult{done: true, next: st.Next}
	if len(s.codeFolders) == 0 || !st.Enabled {
		return res, nil
	}
	next, err := s.jobs.Start(ctx, inventoryJobID)
	switch {
	case err != nil:
		log.Warnf("toolsetup: start the daily audit: %v", err)
	case next != "":
		res.next = next
	default:
		res.info = "Your code folders are being scanned in the background. The packages show at " + endpointsURL + " in a few minutes"
	}
	return res, nil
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
// change to the job. A scan of code folders skips the package lookups, so a
// large laptop takes minutes and not a quarter of an hour.
func (s *Service) inventoryJob() schedule.Job {
	command := append([]string{s.binary("vet")}, s.auditArgs()...)
	if len(s.codeFolders) > 0 {
		command = append(command, "--preset", "inventory")
		for _, dir := range s.codeFolders {
			command = append(command, "--projects", dir)
		}
	}
	return schedule.Job{
		ID:          inventoryJobID,
		Description: "SafeDep endpoint inventory",
		Command:     command,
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
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: "the daily audit job is missing from " + job.Scheduler, Fix: repairCommand})
	case !job.Enabled:
		fix := repairCommand
		if job.Next != "" {
			fix = job.Next
		}
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: "the daily audit job is not enabled in " + job.Scheduler, Fix: fix})
	}
	s.checkCodeFolders(&st)
	return st
}

// vet stops the whole audit for a --projects folder that is gone, so the
// machine packages stop too.
func (s *Service) checkCodeFolders(st *Status) {
	var missing, kept []string
	for _, dir := range s.codeFolders {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			kept = append(kept, dir)
			continue
		}
		missing = append(missing, dir)
	}
	if len(missing) == 0 {
		return
	}
	fix := repairCommand + " --inventory-projects="
	if len(kept) > 0 {
		fix = repairCommand
		for _, dir := range kept {
			fix += " --inventory-projects " + s.quoteArg(dir)
		}
	}
	for _, dir := range missing {
		st.add(StateDegraded, Issue{Code: IssueCodeFolderMissing,
			Detail: "the code folder " + dir + " is gone, so the daily audit fails", Fix: fix})
	}
}

// quoteArg quotes a path for the shell of the person, so a fix with a space
// in a path pastes as one argument.
func (s *Service) quoteArg(arg string) string {
	if s.layout.GOOS == "windows" {
		if strings.ContainsAny(arg, " \t") {
			return `"` + arg + `"`
		}
		return arg
	}
	if !strings.ContainsAny(arg, " \t'\"$`\\") {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}
