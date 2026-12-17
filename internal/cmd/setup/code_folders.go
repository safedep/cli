package setup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/safedep/dry/toolcontract"
	"github.com/safedep/dry/tui"
	"github.com/safedep/dry/tui/prompt"
	"github.com/safedep/dry/usefulerror"

	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
)

func badFolder(human string, cause error) error {
	return usefulerror.NewUsefulError().
		WithCode(usefulerror.ErrBadRequest).
		WithHumanError(human).
		WithHelp("Check the path, then try again").
		Wrap(cause)
}

// codeFolders checks the code folders that a person named and returns each as
// a clean absolute path, in order and without duplicates. The shell expands
// no ~ in --inventory-projects=~/code or in the answer to the question, so
// codeFolders does. Each folder must exist, on the volume of home, because
// vet refuses a folder on another volume. The scheduler refuses a control
// character, and Task Scheduler a quote, so codeFolders refuses them first.
func codeFolders(home, goos string, in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		dir := strings.TrimSpace(raw)
		if dir == "" {
			return nil, badFolder("A code folder is empty", errors.New("setup install: empty code folder"))
		}
		switch {
		case dir == "~":
			dir = home
		case strings.HasPrefix(dir, "~/") || (goos == "windows" && strings.HasPrefix(dir, `~\`)):
			dir = filepath.Join(home, dir[2:])
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, badFolder("Can't read the path "+dir, fmt.Errorf("setup install: code folder %q: %w", dir, err))
		}
		if strings.IndexFunc(abs, unicode.IsControl) >= 0 || (goos == "windows" && strings.Contains(abs, `"`)) {
			return nil, badFolder(fmt.Sprintf("Folder %q has a character that a scheduled job can't use", abs),
				fmt.Errorf("setup install: code folder %q: unsupported character", abs))
		}
		if vol := filepath.VolumeName(home); !strings.EqualFold(filepath.VolumeName(abs), vol) {
			return nil, badFolder(fmt.Sprintf("Folder %s isn't on drive %s, and vet scans only the drive of your home folder", abs, vol),
				fmt.Errorf("setup install: code folder %q: not on volume %q", abs, vol))
		}
		info, err := os.Stat(abs)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil, badFolder("Folder "+abs+" doesn't exist", fmt.Errorf("setup install: code folder %q: %w", abs, err))
		case err != nil:
			return nil, badFolder("Can't read folder "+abs, fmt.Errorf("setup install: code folder %q: %w", abs, err))
		case !info.IsDir():
			return nil, badFolder(abs+" isn't a folder", fmt.Errorf("setup install: code folder %q is not a folder", abs))
		}
		if !slices.Contains(out, abs) {
			out = append(out, abs)
		}
	}
	return out, nil
}

// planCodeFolders returns the code folders of this run: the flag, else the
// answer that the record holds, else the answer to the question. nil means
// that the run has no answer, so the record stays without one and a later run
// at a terminal asks. It runs after the plan of the tools, so it knows the vet
// of the suite and asks nothing that this vet can't do.
func (s *installService) planCodeFolders(in installInput, rep *installReport, rec setuprecord.Record) (*[]string, error) {
	skipped := slices.ContainsFunc(rep.UseCases, func(r useCaseRow) bool { return r.ID == toolcontract.UseCaseInventory && r.Action == actionSkip })
	home, goos := s.inst.Layout.Home, s.inst.Layout.GOOS
	canScan := vetScansCodeFolders(rep)
	switch {
	case in.InventoryProjects != nil && skipped:
		return nil, usefulerror.NewUsefulError().
			WithCode(usefulerror.ErrBadRequest).
			WithHumanError("The inventory use case is skipped, so --inventory-projects can't apply").
			WithHelp("Remove --without inventory, then try again").
			Wrap(errors.New("setup install: --inventory-projects with --without inventory"))
	case skipped:
		return nil, nil
	case in.InventoryProjects != nil:
		folders, err := flagFolders(home, goos, in.InventoryProjects)
		if err != nil {
			return nil, err
		}
		return folders, refuseOldVet(rep, in.Suite, *folders, canScan)
	case rec.InventoryProjects != nil:
		kept := recordedFolders(home, *rec.InventoryProjects)
		if len(kept) > 0 && !canScan {
			return nil, refuseOldVetForRecord(rep, in.Suite)
		}
		return &kept, nil
	case s.interactive && !in.Yes && !in.Check && canScan:
		return s.askCodeFolders(home, goos)
	}
	return nil, nil
}

// An empty --inventory-projects= clears the code folders. An empty value next
// to a folder is a mistake, not a clear.
func flagFolders(home, goos string, values []string) (*[]string, error) {
	if len(values) == 1 && strings.TrimSpace(values[0]) == "" {
		none := []string{}
		return &none, nil
	}
	if slices.ContainsFunc(values, func(v string) bool { return strings.TrimSpace(v) == "" }) {
		return nil, usefulerror.NewUsefulError().
			WithCode(usefulerror.ErrBadRequest).
			WithHumanError("--inventory-projects has an empty value next to a folder").
			WithHelp("Use --inventory-projects= alone to stop scanning code folders, then try again").
			Wrap(errors.New("setup install: --inventory-projects mixes an empty value with folders"))
	}
	dirs, err := codeFolders(home, goos, values)
	if err != nil {
		return nil, err
	}
	return &dirs, nil
}

// A repair run drops a recorded folder that vet refuses, because vet stops the
// whole audit for it. A folder that only can't be read now, such as on a drive
// that is not mounted, stays.
func recordedFolders(home string, recorded []string) []string {
	kept := []string{}
	for _, dir := range recorded {
		if toolsetup.FolderGone(home, dir) {
			tui.Warning("vet can't scan code folder %s, so setup drops it from the daily audit", dir)
			continue
		}
		kept = append(kept, dir)
	}
	return kept
}

func (s *installService) askCodeFolders(home, goos string) (*[]string, error) {
	tui.Info("Where do you keep your code? vet can scan the packages of the repositories there each day " +
		"and send package names, versions and file paths to SafeDep Cloud.")
	for {
		answer, err := s.askText("Folders, separated by commas (Enter to skip):")
		if errors.Is(err, prompt.ErrCancelled) {
			return nil, planDeclined()
		}
		if err != nil {
			return nil, err
		}
		var parts []string
		for part := range strings.SplitSeq(answer, ",") {
			if part = strings.TrimSpace(part); part != "" {
				parts = append(parts, part)
			}
		}
		dirs, err := codeFolders(home, goos, parts)
		var ue usefulerror.UsefulError
		if errors.As(err, &ue) {
			tui.Warning("%s", ue.HumanError())
			continue
		}
		if err != nil {
			return nil, err
		}
		return &dirs, nil
	}
}

// vetScansCodeFolders reports whether the vet of the plan scans code folders.
// A vet that is not a semantic version, such as a dev build, is not refused.
func vetScansCodeFolders(rep *installReport) bool {
	i := slices.IndexFunc(rep.UseCases, func(r useCaseRow) bool { return r.ID == toolcontract.UseCaseInventory })
	return i < 0 || !toolrelease.Older(rep.UseCases[i].Version, toolsetup.CodeFolderMinVet)
}

// refuseOldVetForRecord refuses a repair run whose suite can't scan the code
// folders of the record. The job would otherwise lose the folders that the
// person chose.
func refuseOldVetForRecord(rep *installReport, suite string) error {
	help := "Run safedep setup install --inventory-projects= to stop scanning code folders, then try again"
	if suite != "" {
		help = "Drop --suite, then try again"
	}
	return usefulerror.NewUsefulError().
		WithCode(usefulerror.ErrBadRequest).
		WithHumanError("Suite " + rep.Suite + " has a vet that can't scan your code folders").
		WithHelp(help).
		Wrap(fmt.Errorf("setup install: the vet of suite %s is older than %s", rep.Suite, toolsetup.CodeFolderMinVet))
}

// refuseOldVet refuses code folders for a suite whose vet can't scan them.
// With --suite the person picked that suite. Without it, the newest suite
// has no such vet yet.
func refuseOldVet(rep *installReport, suite string, folders []string, canScan bool) error {
	if len(folders) == 0 || canScan {
		return nil
	}
	help := "Leave out --inventory-projects for now, then try again"
	if suite != "" {
		help = "Drop --suite, then try again"
	}
	return usefulerror.NewUsefulError().
		WithCode(usefulerror.ErrBadRequest).
		WithHumanError("Suite " + rep.Suite + " has a vet that can't scan code folders").
		WithHelp(help).
		Wrap(fmt.Errorf("setup install: the vet of suite %s is older than %s", rep.Suite, toolsetup.CodeFolderMinVet))
}

// macOS asks the person before a background job reads these folders, and a
// job that nobody allowed reads nothing there.
var protectedMacFolders = []string{"Desktop", "Documents", "Downloads", filepath.Join("Library", "Mobile Documents")}

func warnProtectedFolders(home, goos string, folders []string) {
	if goos != "darwin" {
		return
	}
	for _, dir := range folders {
		for _, p := range protectedMacFolders {
			base := filepath.Join(home, p)
			if dir == base || strings.HasPrefix(dir, base+string(filepath.Separator)) {
				tui.Warning("macOS asks before a background job reads %s. If it's blocked, packages in it won't show", displayPath(home, dir))
				break
			}
		}
	}
}

// displayPath shows a folder in the home folder as ~/..., as a person types
// it.
func displayPath(home, dir string) string {
	if home == "" {
		return dir
	}
	if dir == home {
		return "~"
	}
	if rel, ok := strings.CutPrefix(dir, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rel
	}
	return dir
}
