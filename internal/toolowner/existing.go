package toolowner

import (
	"fmt"
	"strings"

	"github.com/safedep/dry/usefulerror"
)

// CodeExistingInstall is the issue code of a refusal because a tool on PATH
// belongs to another owner.
const CodeExistingInstall = "EXISTING_INSTALL"

// ExitCodeRefused is the exit code of a command that refused. The command
// installed nothing. A refusal of a version comes after the manifest sync,
// so the verified manifest and its floor record can be newer.
const ExitCodeRefused = 3

// ExistingInstallError is the refusal of an install while a copy of another
// owner is on PATH. It names each copy, its owner and the commands that
// remove it.
type ExistingInstallError struct {
	Copies []Copy
}

var _ usefulerror.UsefulError = (*ExistingInstallError)(nil)

func (e *ExistingInstallError) Error() string {
	return e.HumanError()
}

func (e *ExistingInstallError) HumanError() string {
	parts := make([]string, 0, len(e.Copies)+1)
	for _, c := range e.Copies {
		parts = append(parts, fmt.Sprintf("%s at %s is installed by %s.", c.Tool, visiblePath(c.Path), channelName(c.Channel)))
	}
	parts = append(parts, "safedep installs no second copy and changed nothing.")
	return strings.Join(parts, " ")
}

// Help lists the steps of every copy in one numbered list, in the order to
// run them.
func (e *ExistingInstallError) Help() string {
	var b strings.Builder
	b.WriteString("Run these commands in order, then run the safedep command again:")
	n := 0
	for _, c := range e.Copies {
		for _, step := range c.Steps {
			n++
			fmt.Fprintf(&b, "\n  %d. %s", n, step)
		}
	}
	for _, c := range e.Copies {
		if c.Tool == "vet" {
			fmt.Fprintf(&b, "\nsafedep installs vet v2, which replaces the vet at %s.", visiblePath(c.Path))
		}
	}
	return b.String()
}

func (e *ExistingInstallError) AdditionalHelp() string { return "" }

func (e *ExistingInstallError) ReferenceURL() string { return "" }

func (e *ExistingInstallError) Code() string { return CodeExistingInstall }

// ExitCode is the exit code that the command returns for this refusal.
func (e *ExistingInstallError) ExitCode() int { return ExitCodeRefused }

func channelName(c Channel) string {
	switch c {
	case ChannelHomebrew:
		return "Homebrew"
	case ChannelNPM:
		return "npm"
	case ChannelPNPM:
		return "pnpm"
	case ChannelBun:
		return "bun"
	case ChannelMSI:
		return "the pmg MSI"
	case ChannelRelease:
		return "a download of a GitHub release"
	}
	return "an unknown owner"
}

func visiblePath(p string) string {
	return strings.Map(visible, p)
}

// Check returns nil when no copy of tools on PATH belongs to another owner.
// Otherwise it returns an *ExistingInstallError. With a nil confirm, as in
// CI or agent mode, it returns at once. At a terminal it shows the copies
// and their commands through confirm, and looks again each time the person
// answers yes, so the person can remove the copies and go on. It never
// removes a copy.
func (f Finder) Check(confirm func(question string) (bool, error), tools ...string) error {
	for {
		copies, err := f.Find(tools...)
		if err != nil {
			return err
		}
		var foreign []Copy
		for _, c := range copies {
			if c.Owner != OwnerSafedep {
				foreign = append(foreign, c)
			}
		}
		if len(foreign) == 0 {
			return nil
		}
		refusal := &ExistingInstallError{Copies: foreign}
		if confirm == nil {
			return refusal
		}
		again, err := confirm(refusal.HumanError() + "\n" + refusal.Help() + "\nCheck again now?")
		if err != nil {
			return err
		}
		if !again {
			return refusal
		}
	}
}
