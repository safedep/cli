package schedule

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/safedep/dry/log"

	"github.com/safedep/cli/internal/orchestrator"
)

const systemctl = "systemctl"

type systemd struct {
	dir  string
	run  orchestrator.Runner
	cron *cron
}

func (s *systemd) absolute(p string) bool {
	return path.IsAbs(p)
}

func (s *systemd) paths(id string) (timer, service, timerPath, servicePath, wantsPath string) {
	timer, service = unitName(id)+".timer", unitName(id)+".service"
	return timer, service, filepath.Join(s.dir, timer), filepath.Join(s.dir, service),
		filepath.Join(s.dir, "timers.target.wants", timer)
}

func (s *systemd) install(ctx context.Context, job Job) (State, error) {
	if !s.managerRuns(ctx) {
		// A job lives in one scheduler. An enabled timer from a time with a
		// systemd manager goes, so the job does not run twice a day.
		removed, err := s.removeUnitFiles(job.ID)
		if err != nil {
			return State{}, err
		}
		st, err := s.cron.install(ctx, job)
		st.Changed = st.Changed || len(removed) > 0
		return st, err
	}
	timer, _, timerPath, servicePath, _ := s.paths(job.ID)
	wroteService, err := writeJobFile(servicePath, []byte(renderService(job)))
	if err != nil {
		return State{}, err
	}
	wroteTimer, err := writeJobFile(timerPath, []byte(renderTimer(job)))
	if err != nil {
		return State{}, err
	}
	st := State{Scheduler: "systemd", Installed: true, Changed: wroteService || wroteTimer, Paths: []string{servicePath, timerPath}}
	// A job lives in one scheduler. A crontab line from a time with no
	// systemd manager goes, so the job does not run twice a day.
	if s.removeCronJob(ctx, job.ID) {
		st.Changed = true
	}
	if !st.Changed && s.enabled(ctx, timer) && !s.reloadPending(ctx, job.ID) {
		st.Enabled = true
		return st, nil
	}
	st.Next = systemctl + " --user daemon-reload && " + systemctl + " --user enable --now " + timer
	if err := s.systemctl(ctx, "daemon-reload"); err != nil {
		log.Warnf("schedule: %v", err)
		return st, nil
	}
	if err := s.systemctl(ctx, "enable", "--now", timer); err != nil {
		log.Warnf("schedule: %v", err)
		return st, nil
	}
	st.Changed, st.Enabled, st.Next = true, true, ""
	return st, nil
}

func (s *systemd) check(ctx context.Context, job Job) (State, error) {
	if !s.managerRuns(ctx) {
		return s.cron.check(ctx, job)
	}
	timer, _, timerPath, servicePath, _ := s.paths(job.ID)
	st := State{Scheduler: "systemd", Installed: true}
	for path, data := range map[string]string{servicePath: renderService(job), timerPath: renderTimer(job)} {
		found, matches, err := jobFileMatches(path, []byte(data))
		if err != nil {
			return State{}, err
		}
		if found {
			st.Paths = append(st.Paths, path)
		}
		st.Installed = st.Installed && matches
	}
	slices.Sort(st.Paths)
	st.Enabled = s.enabled(ctx, timer) && !s.reloadPending(ctx, job.ID)
	return st, nil
}

func (s *systemd) remove(ctx context.Context, id string) (State, error) {
	timer, _, timerPath, _, _ := s.paths(id)
	st := State{Scheduler: "systemd"}
	manager := s.managerRuns(ctx)
	if manager && exists(timerPath) {
		if err := s.systemctl(ctx, "disable", "--now", timer); err != nil {
			log.Warnf("schedule: %v", err)
			st.Next = systemctl + " --user stop " + timer
		}
	}
	removed, err := s.removeUnitFiles(id)
	st.Paths = removed
	st.Changed = len(removed) > 0
	if err != nil {
		return st, err
	}
	if manager && st.Changed {
		if err := s.systemctl(ctx, "daemon-reload"); err != nil {
			log.Warnf("schedule: %v", err)
		}
	}
	if !manager {
		// cron holds the job, so a crontab error keeps the job in the receipt.
		cst, err := s.cron.remove(ctx, id)
		if err != nil {
			return st, err
		}
		st.Changed = st.Changed || cst.Changed
		return st, nil
	}
	if s.removeCronJob(ctx, id) {
		st.Changed = true
	}
	return st, nil
}

// disable removes the link of an enabled timer. The link stays when the user
// has no systemd manager, so the removal of the link disables the timer.
func (s *systemd) removeUnitFiles(id string) ([]string, error) {
	_, _, timerPath, servicePath, wantsPath := s.paths(id)
	var removed []string
	for _, path := range []string{wantsPath, timerPath, servicePath} {
		ok, err := removeJobFile(path)
		if err != nil {
			return removed, err
		}
		if ok {
			removed = append(removed, path)
		}
	}
	return removed, nil
}

// A crontab that the CLI cannot read, such as under cron.deny, must not
// stop the systemd job. The crontab then keeps its lines.
func (s *systemd) removeCronJob(ctx context.Context, id string) bool {
	st, err := s.cron.remove(ctx, id)
	if err != nil {
		log.Warnf("schedule: remove the crontab line of %s: %v", unitName(id), err)
	}
	return st.Changed
}

var managerStates = []string{"running", "degraded", "starting", "initializing", "maintenance", "stopping"}

// is-system-running exits non-zero also for a degraded manager, so the output decides.
func (s *systemd) managerRuns(ctx context.Context) bool {
	res, err := s.run.Run(ctx, orchestrator.Command{Path: systemctl, Args: []string{"--user", "is-system-running"}})
	if err != nil && !isExitError(err) {
		if !errors.Is(err, exec.ErrNotFound) {
			log.Warnf("schedule: %v", err)
		}
		return false
	}
	return slices.Contains(managerStates, strings.TrimSpace(string(res.Stdout)))
}

// A timer that a person stopped stays enabled, and it does not run until the next login.
func (s *systemd) enabled(ctx context.Context, timer string) bool {
	return s.query(ctx, "is-enabled", timer) == "enabled" && s.query(ctx, "is-active", timer) == "active"
}

// A failed daemon-reload leaves the manager on the old units, while the
// files on disk already match the job.
func (s *systemd) reloadPending(ctx context.Context, id string) bool {
	timer, service, _, _, _ := s.paths(id)
	for _, unit := range []string{service, timer} {
		res, err := s.run.Run(ctx, orchestrator.Command{Path: systemctl, Args: []string{"--user", "show", "--property=NeedDaemonReload", "--value", unit}})
		if err == nil && strings.TrimSpace(string(res.Stdout)) == "yes" {
			return true
		}
	}
	return false
}

func (s *systemd) query(ctx context.Context, verb, timer string) string {
	res, err := s.run.Run(ctx, orchestrator.Command{Path: systemctl, Args: []string{"--user", verb, timer}})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(res.Stdout))
}

func (s *systemd) systemctl(ctx context.Context, args ...string) error {
	_, err := s.run.Run(ctx, orchestrator.Command{Path: systemctl, Args: append([]string{"--user"}, args...)})
	return err
}

func renderService(job Job) string {
	return `[Unit]
Description=` + unitText(job.Description) + `

[Service]
Type=oneshot
ExecStart=` + execStart(job.Command) + `
Nice=10
`
}

// The timer runs the job once a day, at a random time in the first hour of
// the day. Persistent runs a missed run when the user manager starts, at
// the next login.
func renderTimer(job Job) string {
	return `[Unit]
Description=` + unitText(job.Description) + `

[Timer]
OnCalendar=daily
RandomizedDelaySec=1h
Persistent=true

[Install]
WantedBy=timers.target
`
}

// systemd expands "%" specifiers in each value, and "$" variables in the
// arguments of ExecStart. Both are doubled so that a value keeps them as text.
func unitText(s string) string {
	return strings.ReplaceAll(s, "%", "%%")
}

func execStart(command []string) string {
	words := make([]string, 0, len(command))
	for i, arg := range command {
		arg = unitText(arg)
		// systemd expands "$$" in an argument and not in the program path.
		if i > 0 {
			arg = strings.ReplaceAll(arg, "$", "$$")
		}
		if arg == "" || strings.ContainsAny(arg, " \t\"'\\;") {
			arg = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(arg) + `"`
		}
		words = append(words, arg)
	}
	return strings.Join(words, " ")
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
