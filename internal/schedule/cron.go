package schedule

import (
	"context"
	"errors"

	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/safedep/cli/internal/orchestrator"
)

const crontab = "crontab"

// ErrBrokenBlock is returned for a crontab with a begin marker of a SafeDep
// job and no end marker, or the reverse. The CLI does not guess where a
// block that a person edited ends.
var ErrBrokenBlock = errors.New("schedule: unmatched safedep marker in the crontab")

type cron struct {
	run orchestrator.Runner
}

func cronMarkers(id string) (begin, end string) {
	return "# >>> safedep " + unitName(id) + " >>>", "# <<< safedep " + unitName(id) + " <<<"
}

// cron runs the line with /bin/sh. Each argument is quoted for sh, and cron
// itself turns a "%" into a new line unless a backslash comes before it.
func cronBlock(job Job) []string {
	begin, end := cronMarkers(job.ID)
	words := make([]string, 0, len(job.Command))
	for _, arg := range job.Command {
		words = append(words, strings.ReplaceAll(shellQuote(arg), "%", `\%`))
	}
	return []string{
		begin,
		"# " + job.Description + ". safedep setup uninstall removes this block.",
		"0 12 * * * " + strings.Join(words, " "),
		end,
	}
}

func (c *cron) install(ctx context.Context, job Job) (State, error) {
	lines, err := c.list(ctx)
	if err != nil {
		return State{}, err
	}
	next, err := replaceBlock(lines, job.ID, cronBlock(job))
	if err != nil {
		return State{}, err
	}
	st := State{Scheduler: "cron", Installed: true, Enabled: true}
	if slices.Equal(next, lines) {
		return st, nil
	}
	if err := c.write(ctx, next); err != nil {
		return State{}, err
	}
	st.Changed = true
	return st, nil
}

func (c *cron) check(ctx context.Context, job Job) (State, error) {
	lines, err := c.list(ctx)
	if errors.Is(err, exec.ErrNotFound) {
		return State{Scheduler: "cron"}, nil
	}
	if err != nil {
		return State{}, err
	}
	block, err := findBlock(lines, job.ID)
	if err != nil {
		return State{}, err
	}
	installed := block != nil && slices.Equal(lines[block[0]:block[1]], cronBlock(job))
	return State{Scheduler: "cron", Installed: installed, Enabled: installed}, nil
}

func (c *cron) remove(ctx context.Context, id string) (State, error) {
	st := State{Scheduler: "cron"}
	lines, err := c.list(ctx)
	if errors.Is(err, exec.ErrNotFound) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	next, err := replaceBlock(lines, id, nil)
	if err != nil || slices.Equal(next, lines) {
		return st, err
	}
	if len(next) == 0 {
		_, err = c.run.Run(ctx, orchestrator.Command{Path: crontab, Args: []string{"-r"}})
	} else {
		err = c.write(ctx, next)
	}
	if err != nil {
		return st, err
	}
	st.Changed = true
	return st, nil
}

// list returns the lines of the crontab of the user. A user with no crontab
// has none. Any other failure, and a read that the output limit cut, is an
// error, so a write never replaces a crontab that the CLI could not read.
func (c *cron) list(ctx context.Context) ([]string, error) {
	res, err := c.run.Run(ctx, orchestrator.Command{Path: crontab, Args: []string{"-l"}})
	var exitErr *orchestrator.ExitError
	if errors.As(err, &exitErr) && strings.Contains(exitErr.Stderr, "no crontab") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, errors.New("schedule: the crontab is larger than the CLI reads")
	}
	text := strings.TrimRight(string(res.Stdout), "\n")
	if text == "" {
		return nil, nil
	}
	return strings.Split(text, "\n"), nil
}

func (c *cron) write(ctx context.Context, lines []string) error {
	_, err := c.run.Run(ctx, orchestrator.Command{Path: crontab, Args: []string{"-"}, Stdin: []byte(strings.Join(lines, "\n") + "\n")})
	return err
}

func findBlock(lines []string, id string) ([]int, error) {
	begin, end := cronMarkers(id)
	start, stop := slices.Index(lines, begin), slices.Index(lines, end)
	switch {
	case start < 0 && stop < 0:
		return nil, nil
	case start < 0 || stop < start ||
		slices.Index(lines[start+1:], begin) >= 0 || slices.Index(lines[stop+1:], end) >= 0:
		return nil, ErrBrokenBlock
	}
	return []int{start, stop + 1}, nil
}

func replaceBlock(lines []string, id string, block []string) ([]string, error) {
	at, err := findBlock(lines, id)
	if err != nil {
		return nil, err
	}
	if at == nil {
		return slices.Concat(lines, block), nil
	}
	return slices.Concat(lines[:at[0]], block, lines[at[1]:]), nil
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:=@,+-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
