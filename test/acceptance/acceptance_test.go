//go:build acceptance

package acceptance

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/safedep/dry/keychain"
	"github.com/stretchr/testify/require"
)

// The organization secrets that SafeDep test suites share. The harness never
// puts them in a script env, because testscript prints that env when a script
// fails. The login command feeds the key on stdin.
const (
	paidKeyVar    = "SAFEDEP_CLOUD_API_KEY"
	paidTenantVar = "SAFEDEP_CLOUD_TENANT_DOMAIN"
	freeKeyVar    = "SAFEDEP_CLOUD_API_KEY_FREE"
	freeTenantVar = "SAFEDEP_CLOUD_TENANT_DOMAIN_FREE"
)

func TestAcceptance(t *testing.T) {
	bin := os.Getenv("SAFEDEP_BIN")
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "build", "safedep"+exeSuffix())
		build := exec.Command("go", "build", "-o", bin, "../../cmd/safedep") //nolint:gosec // bin is a path in the test folder
		build.Stderr = os.Stderr
		require.NoError(t, build.Run(), "build safedep for the acceptance run")
	}
	// The folder of the binary goes on PATH. A copy in a folder of its own
	// keeps a pmg or a vet next to the source binary out of PATH, where
	// setup install would see a tool of another owner.
	bin, err := copyToOwnFolder(t, bin)
	require.NoError(t, err)

	cat, err := loadCatalog("catalog.yaml")
	require.NoError(t, err)
	sel := selectorFromEnv()
	scripts, err := discoverScripts("scripts")
	require.NoError(t, err)

	byDir := map[string][]string{}
	var dirs []string
	for _, s := range scripts {
		if !cat.selects(s.id, sel) {
			continue
		}
		if _, seen := byDir[s.relDir]; !seen {
			dirs = append(dirs, s.relDir)
		}
		byDir[s.relDir] = append(byDir[s.relDir], s.path)
	}
	if len(dirs) == 0 {
		t.Skipf("no acceptance script matches the selector %+v", sel)
	}

	h := &harness{bin: bin}
	for _, dir := range dirs {
		t.Run(dir, func(t *testing.T) {
			testscript.Run(t, testscript.Params{
				Files: byDir[dir],
				Setup: h.setup,
				Cmds: map[string]func(*testscript.TestScript, bool, []string){
					"login": h.cmdLogin,
				},
				Condition: condition,
			})
		})
	}
}

type harness struct {
	bin string
	// envs holds the env of each script by its work folder, so that a command
	// and the teardown run the binary as the script does.
	envs sync.Map
}

// setup gives each script its own home and keychain profile, and removes what
// the script set up when it ends, also when it fails. SafeDep Cloud sees the
// runners as a fixed set of endpoints, one for each OS and architecture.
func (h *harness) setup(env *testscript.Env) error {
	home := filepath.Join(env.WorkDir, "home")
	if err := isolateHome(env, home); err != nil {
		return err
	}
	// HOST_PATH has no copy of safedep, for a script that installs the CLI
	// itself.
	env.Setenv("HOST_PATH", env.Getenv("PATH"))
	env.Setenv("PATH", strings.Join([]string{filepath.Dir(h.bin), linkDir(home), env.Getenv("PATH")}, string(os.PathListSeparator)))
	env.Setenv("SAFEDEP_ENDPOINT_ID", fmt.Sprintf("acceptance-%s-%s", runtime.GOOS, runtime.GOARCH))
	// The OS keychain is shared by every script of the runner. A profile for
	// each script keeps their credentials apart.
	env.Setenv("SAFEDEP_PROFILE", "acceptance-"+filepath.Base(env.WorkDir))
	env.Setenv("SAFEDEP_BIN", h.bin)
	env.Setenv("LINK_DIR", linkDir(home))
	h.envs.Store(env.WorkDir, env)
	env.Defer(func() {
		defer h.envs.Delete(env.WorkDir)
		for _, args := range [][]string{
			{"setup", "uninstall", "--yes", "--insecure-keychain-fallback"},
			{"auth", "logout", "--insecure-keychain-fallback"},
		} {
			if out, err := h.run(env.Vars, nil, args...); err != nil {
				env.T().Log(fmt.Sprintf("teardown: safedep %s: %v\n%s", strings.Join(args, " "), err, out))
			}
		}
	})
	return nil
}

func isolateHome(env *testscript.Env, home string) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	env.Setenv("HOME", home)
	if runtime.GOOS != "windows" {
		for name, dir := range map[string]string{
			"XDG_CONFIG_HOME": ".config",
			"XDG_DATA_HOME":   filepath.Join(".local", "share"),
			"XDG_STATE_HOME":  filepath.Join(".local", "state"),
			"XDG_CACHE_HOME":  ".cache",
		} {
			env.Setenv(name, filepath.Join(home, dir))
		}
		// launchctl and systemctl --user find the session of the runner user
		// through these.
		forwardEnv(env, "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "USER", "LOGNAME", "SHELL")
		return nil
	}
	roaming := filepath.Join(home, "AppData", "Roaming")
	local := filepath.Join(home, "AppData", "Local")
	for _, dir := range []string{roaming, local} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	env.Setenv("USERPROFILE", home)
	env.Setenv("APPDATA", roaming)
	env.Setenv("LOCALAPPDATA", local)
	// install.ps1 picks the archive from PROCESSOR_ARCHITECTURE.
	forwardEnv(env, "ProgramFiles", "ProgramFiles(x86)", "ProgramData", "SystemDrive", "SystemRoot", "windir", "PATHEXT", "ComSpec", "USERNAME",
		"PROCESSOR_ARCHITECTURE", "PROCESSOR_ARCHITEW6432")
	return nil
}

// linkDir is the folder where the CLI puts the links of the tools.
func linkDir(home string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(home, "AppData", "Local", "safedep", "bin")
	}
	return filepath.Join(home, ".local", "bin")
}

// cmdLogin signs the script in with the API key of a test tenant: "login" for
// the tenant with a paid plan, "login free" for the tenant on the free plan.
// The key goes on stdin, so it is in no argument, no env and no log.
func (h *harness) cmdLogin(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("login does not support !")
	}
	keyVar, tenantVar := paidKeyVar, paidTenantVar
	if len(args) == 1 && args[0] == "free" {
		keyVar, tenantVar = freeKeyVar, freeTenantVar
	} else if len(args) > 0 {
		ts.Fatalf("usage: login [free]")
	}
	key, tenant := os.Getenv(keyVar), os.Getenv(tenantVar)
	if key == "" || tenant == "" {
		ts.Fatalf("%s and %s are not set. Guard the script with the cloud condition", keyVar, tenantVar)
	}
	v, ok := h.envs.Load(ts.Getenv("WORK"))
	if !ok {
		ts.Fatalf("no env for this script")
	}
	out, err := h.run(v.(*testscript.Env).Vars, strings.NewReader(key),
		"auth", "login", "--api-key", "--from-stdin", "--tenant", tenant, "--insecure-keychain-fallback")
	ts.Logf("%s", out)
	ts.Check(err)
}

func (h *harness) run(env []string, stdin *strings.Reader, args ...string) (string, error) {
	cmd := exec.Command(h.bin, args...) //nolint:gosec // the binary under test, with arguments of the harness
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// condition answers the script conditions:
//
//   - cloud: the paid tenant's key is present. A fork or a local run has none.
//   - cloudfree: the free tenant's key is present.
//   - keychain: the host has an OS keychain.
//   - root: the run is root, which a managed endpoint file needs.
//   - jobscheduler: the per-user scheduler of the OS runs, so the daily job of
//     inventory can run. A Linux runner has no systemd user manager.
func condition(cond string) (bool, error) {
	switch cond {
	case "cloud":
		return os.Getenv(paidKeyVar) != "" && os.Getenv(paidTenantVar) != "", nil
	case "cloudfree":
		return os.Getenv(freeKeyVar) != "" && os.Getenv(freeTenantVar) != "", nil
	case "keychain":
		kc, err := keychain.New(keychain.Config{AppName: "safedep"})
		if err != nil {
			return false, nil
		}
		return true, kc.Close()
	case "root":
		return isRoot(), nil
	case "jobscheduler":
		return jobSchedulerRuns(), nil
	}
	return false, fmt.Errorf("unknown condition %q", cond)
}

// selector filters guarantees by category and labels. An empty field matches
// every guarantee. A guarantee matches the labels when it has one of them.
type selector struct {
	category string
	labels   []string
}

func (s selector) empty() bool { return s.category == "" && len(s.labels) == 0 }

// selects reports whether the script with id runs under sel. A script with no
// catalog entry runs only when the selector is empty, so a filtered run never
// picks a script that the catalog does not name.
func (c *catalog) selects(id string, sel selector) bool {
	g, ok := c.byID[id]
	if !ok {
		return sel.empty()
	}
	if sel.category != "" && g.Category != sel.category {
		return false
	}
	if len(sel.labels) > 0 && !slices.ContainsFunc(sel.labels, func(l string) bool { return slices.Contains(g.Labels, l) }) {
		return false
	}
	return true
}

// systemdManagerStates are the states of a systemd user manager that runs
// timers. The CLI reads the same states before it enables the daily job.
var systemdManagerStates = []string{"running", "degraded", "starting", "initializing", "maintenance", "stopping"}

func jobSchedulerRuns() bool {
	switch runtime.GOOS {
	case "linux":
		// is-system-running exits non-zero also for a degraded manager, so the
		// output decides.
		out, err := exec.Command("systemctl", "--user", "is-system-running").Output()
		var exitErr *exec.ExitError
		if err != nil && !errors.As(err, &exitErr) {
			return false
		}
		return slices.Contains(systemdManagerStates, strings.TrimSpace(string(out)))
	case "darwin":
		return exec.Command("/bin/launchctl", "print", fmt.Sprintf("gui/%d", os.Getuid())).Run() == nil //nolint:gosec // a fixed binary and the uid of the run
	}
	return true
}

func selectorFromEnv() selector {
	sel := selector{category: strings.TrimSpace(os.Getenv("ACCEPTANCE_CATEGORY"))}
	for _, l := range strings.Split(os.Getenv("ACCEPTANCE_LABELS"), ",") {
		if l = strings.TrimSpace(l); l != "" {
			sel.labels = append(sel.labels, l)
		}
	}
	return sel
}

func forwardEnv(env *testscript.Env, keys ...string) {
	for _, key := range keys {
		if v, ok := os.LookupEnv(key); ok && v != "" {
			env.Setenv(key, v)
		}
	}
}

func copyToOwnFolder(t *testing.T, src string) (string, error) {
	data, err := os.ReadFile(src) //nolint:gosec // SAFEDEP_BIN names the binary under test
	if err != nil {
		return "", err
	}
	dst := filepath.Join(t.TempDir(), "safedep"+exeSuffix())
	return dst, os.WriteFile(dst, data, 0o700) //nolint:gosec // the binary under test must be executable
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}
