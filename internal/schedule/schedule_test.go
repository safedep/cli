package schedule

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/orchestrator"
)

func inventoryJob(program string) Job {
	return Job{ID: "user-inventory", Description: "SafeDep endpoint inventory", Command: []string{program, "endpoint", "audit"}}
}

// fileTree lists the files and links under dir, so a test sees what a
// remove left.
func fileTree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, err := filepath.Rel(dir, path)
			require.NoError(t, err)
			out = append(out, rel)
		}
		return nil
	})
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return out
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.Mode().Perm()
}

func launchdScheduler(t *testing.T) (*Scheduler, *fakeRunner, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "Library", "LaunchAgents")
	f := newFakeRunner()
	f.replies["/bin/launchctl print gui/501/io.safedep.user.inventory"] = reply{exitCode: 113}
	return &Scheduler{b: &launchd{dir: dir, uid: 501, run: f}}, f, dir
}

// The daily audit on macOS is a LaunchAgent of the user. launchd refuses an
// agent file that others can write.
func TestLaunchdInstallWritesTheAgentAndLoadsIt(t *testing.T) {
	s, f, dir := launchdScheduler(t)

	st, err := s.Install(context.Background(), inventoryJob("/Users/dev/.local/bin/vet"))

	require.NoError(t, err)
	path := filepath.Join(dir, "io.safedep.user.inventory.plist")
	assert.Equal(t, State{Scheduler: "launchd", Installed: true, Enabled: true, Changed: true, Paths: []string{path}}, st)
	assert.Equal(t, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>io.safedep.user.inventory</string>
	<key>ProgramArguments</key>
	<array>
		<string>/Users/dev/.local/bin/vet</string>
		<string>endpoint</string>
		<string>audit</string>
	</array>
	<key>StartCalendarInterval</key>
	<dict>
		<key>Hour</key>
		<integer>12</integer>
		<key>Minute</key>
		<integer>0</integer>
	</dict>
	<key>ProcessType</key>
	<string>Background</string>
</dict>
</plist>
`, readFile(t, path))
	assert.Equal(t, os.FileMode(0o644), fileMode(t, path))
	assert.Equal(t, []string{
		"/bin/launchctl print gui/501/io.safedep.user.inventory",
		"/bin/launchctl bootstrap gui/501 " + path,
	}, f.lines())
}

// setup install runs again to repair. A job that is in place and loaded
// must not restart.
func TestLaunchdSecondInstallChangesNothing(t *testing.T) {
	s, f, _ := launchdScheduler(t)
	job := inventoryJob("/Users/dev/.local/bin/vet")
	_, err := s.Install(context.Background(), job)
	require.NoError(t, err)
	delete(f.replies, "/bin/launchctl print gui/501/io.safedep.user.inventory")
	f.calls = nil

	st, err := s.Install(context.Background(), job)

	require.NoError(t, err)
	assert.False(t, st.Changed)
	assert.True(t, st.Enabled)
	assert.Equal(t, []string{"/bin/launchctl print gui/501/io.safedep.user.inventory"}, f.lines())
}

// launchd keeps the old definition of a loaded agent, so a changed agent
// goes out and comes back in.
func TestLaunchdInstallReloadsAChangedAgent(t *testing.T) {
	s, f, dir := launchdScheduler(t)
	_, err := s.Install(context.Background(), inventoryJob("/Users/dev/.local/bin/vet"))
	require.NoError(t, err)
	delete(f.replies, "/bin/launchctl print gui/501/io.safedep.user.inventory")
	f.calls = nil

	st, err := s.Install(context.Background(), inventoryJob("/Users/dev/bin/vet"))

	require.NoError(t, err)
	assert.True(t, st.Changed)
	assert.Contains(t, readFile(t, filepath.Join(dir, "io.safedep.user.inventory.plist")), "<string>/Users/dev/bin/vet</string>")
	assert.Equal(t, []string{
		"/bin/launchctl print gui/501/io.safedep.user.inventory",
		"/bin/launchctl bootout gui/501/io.safedep.user.inventory",
		"/bin/launchctl bootstrap gui/501 " + filepath.Join(dir, "io.safedep.user.inventory.plist"),
	}, f.lines())
}

// Over SSH a Mac has no login session to load the agent into. The agent
// stays and loads at the next login, and the user gets the command.
func TestLaunchdInstallKeepsTheAgentWhenLaunchctlRefuses(t *testing.T) {
	s, f, dir := launchdScheduler(t)
	path := filepath.Join(dir, "io.safedep.user.inventory.plist")
	f.replies["/bin/launchctl bootstrap gui/501 "+path] = reply{exitCode: 125, stderr: "Domain does not support specified action"}
	job := inventoryJob("/Users/dev/.local/bin/vet")

	st, err := s.Install(context.Background(), job)

	require.NoError(t, err)
	assert.False(t, st.Enabled)
	assert.Equal(t, "/bin/launchctl bootstrap gui/501 "+path, st.Next)
	checked, err := s.Check(context.Background(), job)
	require.NoError(t, err)
	assert.Equal(t, State{Scheduler: "launchd", Installed: true, Paths: []string{path}}, checked)
}

func TestLaunchdRemoveAfterInstallLeavesNothing(t *testing.T) {
	s, f, dir := launchdScheduler(t)
	job := inventoryJob("/Users/dev/.local/bin/vet")
	_, err := s.Install(context.Background(), job)
	require.NoError(t, err)
	delete(f.replies, "/bin/launchctl print gui/501/io.safedep.user.inventory")
	f.calls = nil

	st, err := s.Remove(context.Background(), job.ID)

	require.NoError(t, err)
	assert.True(t, st.Changed)
	assert.Empty(t, fileTree(t, dir))
	assert.Contains(t, f.lines(), "/bin/launchctl bootout gui/501/io.safedep.user.inventory")
	checked, err := s.Check(context.Background(), job)
	require.NoError(t, err)
	assert.False(t, checked.Installed)
}

func systemdScheduler(t *testing.T) (*Scheduler, *fakeRunner, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".config", "systemd", "user")
	f := newFakeRunner()
	f.replies["systemctl --user is-system-running"] = reply{stdout: "degraded\n", exitCode: 1}
	return &Scheduler{b: &systemd{dir: dir, run: f, cron: &cron{run: f}}}, f, dir
}

// The daily audit on Linux is a systemd user timer. A degraded manager
// still runs timers.
func TestSystemdInstallWritesTheUnitsAndEnablesTheTimer(t *testing.T) {
	s, f, dir := systemdScheduler(t)
	f.crontab("")

	st, err := s.Install(context.Background(), inventoryJob("/home/dev/.local/bin/vet"))

	require.NoError(t, err)
	service := filepath.Join(dir, "safedep-user-inventory.service")
	timer := filepath.Join(dir, "safedep-user-inventory.timer")
	assert.Equal(t, State{Scheduler: "systemd", Installed: true, Enabled: true, Changed: true, Paths: []string{service, timer}}, st)
	assert.Equal(t, `[Unit]
Description=SafeDep endpoint inventory

[Service]
Type=oneshot
ExecStart=/home/dev/.local/bin/vet endpoint audit
Nice=10
`, readFile(t, service))
	assert.Equal(t, `[Unit]
Description=SafeDep endpoint inventory

[Timer]
OnCalendar=daily
RandomizedDelaySec=1h
Persistent=true

[Install]
WantedBy=timers.target
`, readFile(t, timer))
	assert.Equal(t, os.FileMode(0o644), fileMode(t, service))
	assert.Equal(t, os.FileMode(0o644), fileMode(t, timer))
	assert.Equal(t, []string{
		"systemctl --user is-system-running",
		"crontab -l",
		"systemctl --user daemon-reload",
		"systemctl --user enable --now safedep-user-inventory.timer",
	}, f.lines())
}

func TestSystemdRemoveAfterInstallLeavesNothing(t *testing.T) {
	s, f, dir := systemdScheduler(t)
	f.crontab("")
	job := inventoryJob("/home/dev/.local/bin/vet")
	_, err := s.Install(context.Background(), job)
	require.NoError(t, err)
	// systemctl enable links the timer into timers.target.wants.
	wants := filepath.Join(dir, "timers.target.wants")
	require.NoError(t, os.MkdirAll(wants, 0o700))
	require.NoError(t, os.Symlink(filepath.Join(dir, "safedep-user-inventory.timer"), filepath.Join(wants, "safedep-user-inventory.timer")))
	f.calls = nil

	st, err := s.Remove(context.Background(), job.ID)

	require.NoError(t, err)
	assert.True(t, st.Changed)
	assert.Empty(t, fileTree(t, dir))
	assert.Equal(t, []string{
		"systemctl --user is-system-running",
		"systemctl --user disable --now safedep-user-inventory.timer",
		"systemctl --user daemon-reload",
		"crontab -l",
	}, f.lines())
}

// A person can stop the timer and leave it enabled. The job then does not run,
// so setup status must report it, and setup install must start it again.
func TestSystemdInstallStartsAStoppedTimerThatIsStillEnabled(t *testing.T) {
	s, f, _ := systemdScheduler(t)
	f.crontab("")
	job := inventoryJob("/home/dev/.local/bin/vet")
	_, err := s.Install(context.Background(), job)
	require.NoError(t, err)
	f.replies["systemctl --user is-enabled safedep-user-inventory.timer"] = reply{stdout: "enabled\n"}
	f.replies["systemctl --user is-active safedep-user-inventory.timer"] = reply{stdout: "inactive\n", exitCode: 3}

	checked, err := s.Check(context.Background(), job)

	require.NoError(t, err)
	assert.True(t, checked.Installed)
	assert.False(t, checked.Enabled)

	f.calls = nil
	st, err := s.Install(context.Background(), job)

	require.NoError(t, err)
	assert.True(t, st.Enabled)
	assert.Contains(t, f.lines(), "systemctl --user enable --now safedep-user-inventory.timer")

	f.replies["systemctl --user is-active safedep-user-inventory.timer"] = reply{stdout: "active\n"}
	f.calls = nil
	st, err = s.Install(context.Background(), job)

	require.NoError(t, err)
	assert.True(t, st.Enabled)
	assert.False(t, st.Changed)
	assert.NotContains(t, f.lines(), "systemctl --user enable --now safedep-user-inventory.timer")

	// A daemon-reload that failed leaves the manager on the old command.
	f.replies["systemctl --user show --property=NeedDaemonReload --value safedep-user-inventory.service"] = reply{stdout: "yes\n"}
	checked, err = s.Check(context.Background(), job)
	require.NoError(t, err)
	assert.False(t, checked.Enabled)
	f.calls = nil
	st, err = s.Install(context.Background(), job)

	require.NoError(t, err)
	assert.True(t, st.Enabled)
	assert.Contains(t, f.lines(), "systemctl --user daemon-reload")
}

// cron.deny can refuse the user. The crontab then holds no line of the job,
// and the systemd job must still install and remove.
func TestSystemdJobDoesNotDependOnAReadableCrontab(t *testing.T) {
	s, f, dir := systemdScheduler(t)
	f.replies["crontab -l"] = reply{exitCode: 1, stderr: "You (dev) are not allowed to use this program (crontab)"}
	job := inventoryJob("/home/dev/.local/bin/vet")

	st, err := s.Install(context.Background(), job)

	require.NoError(t, err)
	assert.True(t, st.Enabled)
	assert.Contains(t, f.lines(), "systemctl --user enable --now safedep-user-inventory.timer")

	_, err = s.Remove(context.Background(), job.ID)

	require.NoError(t, err)
	assert.Empty(t, fileTree(t, dir))
}

// WSL with systemd off has no user manager. The job then is a line in the
// crontab of the user, between markers, and the other lines stay.
func TestNoSystemdManagerPutsTheJobInTheCrontab(t *testing.T) {
	s, f, dir := systemdScheduler(t)
	f.replies["systemctl --user is-system-running"] = reply{stdout: "offline\n", exitCode: 1, stderr: "Failed to connect to bus"}
	original := "MAILTO=dev\n0 1 * * * /usr/local/bin/backup\n"
	table := f.crontab(original)
	job := inventoryJob("/home/dev/my tools/.local/bin/vet")

	st, err := s.Install(context.Background(), job)

	require.NoError(t, err)
	assert.Equal(t, State{Scheduler: "cron", Installed: true, Enabled: true, Changed: true}, st)
	assert.Equal(t, `MAILTO=dev
0 1 * * * /usr/local/bin/backup
# >>> safedep safedep-user-inventory >>>
# SafeDep endpoint inventory. safedep setup uninstall removes this block.
0 12 * * * '/home/dev/my tools/.local/bin/vet' endpoint audit
# <<< safedep safedep-user-inventory <<<
`, *table)
	assert.Empty(t, fileTree(t, dir))
	checked, err := s.Check(context.Background(), job)
	require.NoError(t, err)
	assert.True(t, checked.Installed)

	_, err = s.Remove(context.Background(), job.ID)

	require.NoError(t, err)
	assert.Equal(t, original, *table)
}

// A timer from a time with a systemd manager stays enabled for the next
// login. The cron job must replace it, or the job runs twice a day.
func TestNoSystemdManagerRemovesTheTimerOfAnEarlierInstall(t *testing.T) {
	s, f, dir := systemdScheduler(t)
	table := f.crontab("")
	job := inventoryJob("/home/dev/.local/bin/vet")
	_, err := s.Install(context.Background(), job)
	require.NoError(t, err)
	wants := filepath.Join(dir, "timers.target.wants")
	require.NoError(t, os.MkdirAll(wants, 0o700))
	require.NoError(t, os.Symlink(filepath.Join(dir, "safedep-user-inventory.timer"), filepath.Join(wants, "safedep-user-inventory.timer")))
	f.replies["systemctl --user is-system-running"] = reply{stdout: "offline\n", exitCode: 1}

	st, err := s.Install(context.Background(), job)

	require.NoError(t, err)
	assert.Equal(t, State{Scheduler: "cron", Installed: true, Enabled: true, Changed: true}, st)
	assert.Empty(t, fileTree(t, dir))
	assert.Contains(t, *table, "# >>> safedep safedep-user-inventory >>>")
}

// A crontab that held only the job goes away with it.
func TestCrontabRemoveOfTheLastJobDeletesTheCrontab(t *testing.T) {
	s, f, _ := systemdScheduler(t)
	f.replies["systemctl --user is-system-running"] = reply{missing: true}
	table := f.crontab("")
	job := inventoryJob("/home/dev/.local/bin/vet")
	_, err := s.Install(context.Background(), job)
	require.NoError(t, err)
	require.NotEmpty(t, *table)

	_, err = s.Remove(context.Background(), job.ID)

	require.NoError(t, err)
	assert.Empty(t, *table)
	assert.Contains(t, f.lines(), "crontab -r")
}

func TestCrontabIsNotWrittenAndTheJobIsNotRemovedWhenTheCrontabCannotBeRead(t *testing.T) {
	cases := map[string]reply{
		"unreadable":              {exitCode: 1, stderr: "crontab: permission denied"},
		"broken block":            {stdout: "# >>> safedep safedep-user-inventory >>>\n0 12 * * * /bin/true\n"},
		"cut by the output limit": {stdout: "0 1 * * * /usr/local/bin/backup\n", truncated: true},
	}
	for name, list := range cases {
		t.Run(name, func(t *testing.T) {
			s, f, _ := systemdScheduler(t)
			f.replies["systemctl --user is-system-running"] = reply{stdout: "offline\n", exitCode: 1}
			f.replies["crontab -l"] = list

			_, err := s.Install(context.Background(), inventoryJob("/home/dev/.local/bin/vet"))

			require.Error(t, err)

			// With no systemd manager, cron is the scheduler. The error keeps
			// the job in the receipt, so a second uninstall removes it.
			_, err = s.Remove(context.Background(), "user-inventory")

			require.Error(t, err)
			assert.NotContains(t, f.lines(), "crontab -")
			assert.NotContains(t, f.lines(), "crontab -r")
		})
	}
}

func windowsScheduler(t *testing.T) (*Scheduler, *fakeRunner, string) {
	t.Helper()
	temp := t.TempDir()
	f := newFakeRunner()
	return &Scheduler{b: &taskScheduler{run: f, tempDir: temp, userSID: func() (string, error) { return testSID, nil }}}, f, temp
}

const testSID = "S-1-5-21-1004336348-1177238915-682003330-1001"

const testTask = `SafeDep\UserInventory-` + testSID

const windowsVet = `C:\Users\dev\AppData\Local\safedep\bin\vet.exe`

const wantTask = `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>SafeDep endpoint inventory</Description>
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
      <Command>C:\Users\dev\AppData\Local\safedep\bin\vet.exe</Command>
      <Arguments>endpoint audit</Arguments>
    </Exec>
  </Actions>
</Task>
`

// The daily audit on Windows is a task of the user, with no admin. Task
// Scheduler reads the XML file in the encoding that its declaration names.
// The task folder is shared by every account, so the name holds the SID of
// the user, and a second account gets a task of its own.
func TestTaskInstallRegistersTheTaskOfTheUser(t *testing.T) {
	s, f, temp := windowsScheduler(t)
	f.replies[`schtasks /Query /TN `+testTask+` /XML`] = reply{exitCode: 1, stderr: "ERROR: The system cannot find the file specified."}
	var xmlFile, registered string
	f.onRun = func(c orchestrator.Command) {
		if len(c.Args) > 0 && c.Args[0] == "/Create" {
			xmlFile = c.Args[len(c.Args)-1]
			data, err := os.ReadFile(xmlFile)
			require.NoError(t, err)
			registered = string(decodeOutput(data))
			assert.Equal(t, []byte{0xFF, 0xFE}, data[:2])
		}
	}

	st, err := s.Install(context.Background(), inventoryJob(windowsVet))

	require.NoError(t, err)
	assert.Equal(t, State{Scheduler: "task", Installed: true, Enabled: true, Changed: true}, st)
	assert.Equal(t, []string{
		`schtasks /Query /TN ` + testTask + ` /XML`,
		`schtasks /Create /F /TN ` + testTask + ` /XML ` + xmlFile,
	}, f.lines())
	assert.Equal(t, wantTask, registered)
	assert.Empty(t, fileTree(t, temp), "the XML file goes after the create")
}

// schtasks prints the task in UTF-16 on some versions of Windows.
func TestTaskCheckComparesTheCommandOfTheTask(t *testing.T) {
	s, f, _ := windowsScheduler(t)
	f.replies[`schtasks /Query /TN `+testTask+` /XML`] = reply{stdout: string(utf16File(wantTask))}

	st, err := s.Check(context.Background(), inventoryJob(windowsVet))
	require.NoError(t, err)
	assert.Equal(t, State{Scheduler: "task", Installed: true, Enabled: true}, st)

	st, err = s.Check(context.Background(), inventoryJob(`C:\Users\dev\old\vet.exe`))
	require.NoError(t, err)
	assert.False(t, st.Installed, "a task that runs another program is not the job")

	f.calls = nil
	st, err = s.Install(context.Background(), inventoryJob(windowsVet))
	require.NoError(t, err)
	assert.False(t, st.Changed)
	assert.Len(t, f.calls, 1, "a task in place is not created again")
}

func TestTaskRemoveDeletesOnlyATaskThatExists(t *testing.T) {
	s, f, _ := windowsScheduler(t)
	f.replies[`schtasks /Query /TN `+testTask] = reply{exitCode: 1}

	st, err := s.Remove(context.Background(), "user-inventory")
	require.NoError(t, err)
	assert.False(t, st.Changed)
	assert.Equal(t, []string{`schtasks /Query /TN ` + testTask}, f.lines())

	delete(f.replies, `schtasks /Query /TN `+testTask)
	f.calls = nil
	st, err = s.Remove(context.Background(), "user-inventory")
	require.NoError(t, err)
	assert.True(t, st.Changed)
	assert.Equal(t, []string{`schtasks /Query /TN ` + testTask, `schtasks /Delete /F /TN ` + testTask}, f.lines())
}

// The job text goes into unit files, a property list, task XML and a
// crontab line. A new line or a quote there could add a command.
func TestInstallRefusesAJobThatCouldAddACommand(t *testing.T) {
	cases := map[string]struct {
		s   func(t *testing.T) (*Scheduler, *fakeRunner, string)
		job Job
	}{
		"id with a dot":        {systemdScheduler, Job{ID: "user.inventory", Command: []string{"/bin/vet"}}},
		"id with a separator":  {systemdScheduler, Job{ID: "../x", Command: []string{"/bin/vet"}}},
		"relative program":     {systemdScheduler, Job{ID: "user-inventory", Command: []string{"vet"}}},
		"no command":           {launchdScheduler, Job{ID: "user-inventory"}},
		"new line":             {systemdScheduler, Job{ID: "user-inventory", Command: []string{"/bin/vet", "audit\nExecStartPost=/bin/sh"}}},
		"new line in text":     {launchdScheduler, Job{ID: "user-inventory", Description: "a\nb", Command: []string{"/bin/vet"}}},
		"unix path on windows": {windowsScheduler, Job{ID: "user-inventory", Command: []string{"/bin/vet"}}},
		"quote on windows":     {windowsScheduler, Job{ID: "user-inventory", Command: []string{windowsVet, `a" & calc & "`}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, f, _ := tc.s(t)

			_, err := s.Install(context.Background(), tc.job)

			require.ErrorIs(t, err, ErrInvalidJob)
			assert.Empty(t, f.calls)
		})
	}
}

// A home folder can hold a space, a "%" or a "$". Each scheduler must run
// the same program with the same arguments.
func TestEachSchedulerQuotesTheCommandForItsOwnParser(t *testing.T) {
	command := []string{"/home/a b/100%/$HOME/vet", "it's", `C:\x y\`}
	assert.Equal(t, `"/home/a b/100%%/$HOME/vet" "it's" "C:\\x y\\"`, execStart(command))
	assert.Equal(t, `/home/dev/vet "a $$HOME"`, execStart([]string{"/home/dev/vet", "a $HOME"}))
	assert.Equal(t, `0 12 * * * '/home/a b/100\%/$HOME/vet' 'it'\''s' 'C:\x y\'`,
		cronBlock(Job{ID: "user-inventory", Command: command})[2])
	assert.Equal(t, `it's "C:\x y\\"`, taskArguments(command[1:]))
}
