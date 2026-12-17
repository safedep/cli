package toolsetup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/safedep/dry/log"
	"github.com/safedep/dry/toolcontract"

	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/shellword"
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
	useCase:  toolcontract.UseCaseInventory,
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
	repair := s.repairCommand(s.layout.GOOS == "windows")
	job, err := s.jobs.Check(ctx, s.inventoryJob())
	switch {
	case err != nil:
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: err.Error(), Fix: repair})
	case !job.Installed:
		st.add(StateDegraded, Issue{Code: IssuePerUserJobMissing, Detail: "the daily audit job is missing from " + job.Scheduler, Fix: repair})
	case !job.Enabled:
		fix := repair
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
		if FolderGone(s.layout.Home, dir) {
			missing = append(missing, dir)
			continue
		}
		kept = append(kept, dir)
	}
	if len(missing) == 0 {
		return
	}
	windows := s.layout.GOOS == "windows"
	repair := s.repairCommand(windows)
	fix := repair + " --inventory-projects="
	if len(kept) > 0 {
		fix = repair
		for _, dir := range kept {
			fix += " --inventory-projects " + shellword.Quote(dir, windows)
		}
	}
	for _, dir := range missing {
		st.add(StateDegraded, Issue{Code: IssueCodeFolderMissing,
			Detail: "the code folder " + dir + " is missing, isn't a folder, or isn't on the drive of the home folder, so the daily audit fails", Fix: fix})
	}
}

// repairCommand keeps the profile of setup, so the repair run writes the job
// for the same profile.
func (s *Service) repairCommand(windows bool) string {
	if s.profile == "" {
		return repairCommand
	}
	return repairCommand + " --profile " + shellword.Quote(s.profile, windows)
}

// FolderGone reports a code folder that vet refuses at each audit: it is
// missing, is not a folder, has a file in its path, or is on another volume
// than home. A folder that only can't be read now, such as on a drive that is
// not mounted, is not gone.
func FolderGone(home, dir string) bool {
	if !strings.EqualFold(filepath.VolumeName(dir), filepath.VolumeName(home)) {
		return true
	}
	info, err := os.Stat(dir)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
	}
	return !info.IsDir()
}
