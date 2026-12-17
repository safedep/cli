package schedule

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"

	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/safedep/dry/log"

	"github.com/safedep/cli/internal/orchestrator"
)

const schtasks = "schtasks"

type taskScheduler struct {
	run     orchestrator.Runner
	tempDir string
	userSID func() (string, error)
}

func (t *taskScheduler) taskName(id string) (string, error) {
	sid, err := t.userSID()
	if err != nil {
		return "", fmt.Errorf("schedule: read the SID of the user: %w", err)
	}
	return taskName(id, sid), nil
}

var windowsAbsolute = regexp.MustCompile(`^([A-Za-z]:\\|\\\\)`)

func (t *taskScheduler) absolute(path string) bool {
	return windowsAbsolute.MatchString(path)
}

// A task holds no quote: CreateProcess reads the arguments with its own
// quote rules, and a quote in a path is an attack, not a folder name.
func (t *taskScheduler) validate(job Job) error {
	for _, arg := range job.Command {
		if strings.Contains(arg, `"`) {
			return fmt.Errorf("%w: %q holds a quote", ErrInvalidJob, arg)
		}
	}
	return nil
}

func (t *taskScheduler) install(ctx context.Context, job Job) (State, error) {
	if err := t.validate(job); err != nil {
		return State{}, err
	}
	current, err := t.check(ctx, job)
	if err != nil {
		return State{}, err
	}
	if current.Installed && current.Enabled {
		return current, nil
	}
	name, err := t.taskName(job.ID)
	if err != nil {
		return State{}, err
	}
	dir, err := os.MkdirTemp(t.tempDir, "safedep-task-")
	if err != nil {
		return State{}, err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Warnf("schedule: remove %s: %v", dir, err)
		}
	}()
	file := filepath.Join(dir, "task.xml")
	if err := os.WriteFile(file, utf16File(renderTask(job)), 0o600); err != nil {
		return State{}, err
	}
	// /F replaces a task of the same name, so a changed command takes the
	// place of the old one.
	_, err = t.run.Run(ctx, orchestrator.Command{Path: schtasks, Args: []string{"/Create", "/F", "/TN", name, "/XML", file}})
	if err != nil {
		return State{}, err
	}
	return State{Scheduler: "task", Installed: true, Enabled: true, Changed: true}, nil
}

func (t *taskScheduler) check(ctx context.Context, job Job) (State, error) {
	st := State{Scheduler: "task"}
	name, err := t.taskName(job.ID)
	if err != nil {
		return State{}, err
	}
	res, err := t.run.Run(ctx, orchestrator.Command{Path: schtasks, Args: []string{"/Query", "/TN", name, "/XML"}})
	if isExitError(err) {
		return st, nil
	}
	if err != nil {
		return State{}, err
	}
	var task struct {
		Enabled string `xml:"Settings>Enabled"`
		Command string `xml:"Actions>Exec>Command"`
		Args    string `xml:"Actions>Exec>Arguments"`
	}
	dec := xml.NewDecoder(bytes.NewReader(decodeOutput(res.Stdout)))
	// The output says UTF-16 in its declaration, but decodeOutput already
	// made it UTF-8.
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	if err := dec.Decode(&task); err != nil {
		return State{}, fmt.Errorf("schedule: read task %s: %w", name, err)
	}
	st.Installed = task.Command == job.Command[0] && task.Args == taskArguments(job.Command[1:])
	st.Enabled = task.Enabled != "false"
	return st, nil
}

func (t *taskScheduler) remove(ctx context.Context, id string) (State, error) {
	st := State{Scheduler: "task"}
	name, err := t.taskName(id)
	if err != nil {
		return st, err
	}
	// A task that does not exist gives an error with a message in the
	// language of Windows, so the query decides first.
	if _, err := t.run.Run(ctx, orchestrator.Command{Path: schtasks, Args: []string{"/Query", "/TN", name}}); err != nil {
		if isExitError(err) {
			return st, nil
		}
		return st, err
	}
	if _, err := t.run.Run(ctx, orchestrator.Command{Path: schtasks, Args: []string{"/Delete", "/F", "/TN", name}}); err != nil {
		return st, err
	}
	st.Changed = true
	return st, nil
}

func (t *taskScheduler) start(ctx context.Context, id string) (string, error) {
	name, err := t.taskName(id)
	if err != nil {
		return "", err
	}
	if _, err := t.run.Run(ctx, orchestrator.Command{Path: schtasks, Args: []string{"/Run", "/TN", name}}); err != nil {
		log.Warnf("schedule: %v", err)
		return schtasks + " /Run /TN " + taskArguments([]string{name}), nil
	}
	return "", nil
}

// The task runs once a day while the user is logged on, at a random time
// in the hour after 12:00. StartWhenAvailable runs a missed run at the next
// logon. The task runs with the rights of the user and no more.
func renderTask(job Job) string {
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>` + xmlText(job.Description) + `</Description>
  </RegistrationInfo>
  <Triggers>
    <CalendarTrigger>
      <StartBoundary>2026-01-01T12:00:00</StartBoundary>
      <Enabled>true</Enabled>
      <RandomDelay>PT1H</RandomDelay>
      <ScheduleByDay>
        <DaysInterval>1</DaysInterval>
      </ScheduleByDay>
    </CalendarTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <Hidden>true</Hidden>
    <ExecutionTimeLimit>PT1H</ExecutionTimeLimit>
    <Enabled>true</Enabled>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>` + xmlText(job.Command[0]) + `</Command>
      <Arguments>` + xmlText(taskArguments(job.Command[1:])) + `</Arguments>
    </Exec>
  </Actions>
</Task>
`
}

// validate refuses a quote, so backslashes need doubling only before the closing quote.
func taskArguments(args []string) string {
	words := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "" || strings.ContainsAny(arg, " \t") {
			trailing := len(arg) - len(strings.TrimRight(arg, `\`))
			arg = `"` + arg + strings.Repeat(`\`, trailing) + `"`
		}
		words = append(words, arg)
	}
	return strings.Join(words, " ")
}

// Task Scheduler reads the file in the encoding that its declaration names.
func utf16File(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, 2, 2+2*len(units))
	binary.LittleEndian.PutUint16(out, 0xFEFF)
	for _, u := range units {
		out = binary.LittleEndian.AppendUint16(out, u)
	}
	return out
}

// schtasks writes UTF-16 to a pipe on some versions of Windows and UTF-8 on others.
func decodeOutput(b []byte) []byte {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if !bytes.HasPrefix(b, []byte{0xFF, 0xFE}) && (utf8.Valid(b) && bytes.IndexByte(b, 0) < 0) {
		return b
	}
	b = bytes.TrimPrefix(b, []byte{0xFF, 0xFE})
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		units = append(units, binary.LittleEndian.Uint16(b[i:]))
	}
	return []byte(string(utf16.Decode(units)))
}
