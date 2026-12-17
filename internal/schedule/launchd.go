package schedule

import (
	"bytes"
	"context"
	"html"
	"path"
	"path/filepath"
	"strconv"

	"github.com/safedep/dry/log"

	"github.com/safedep/cli/internal/orchestrator"
)

const launchctl = "/bin/launchctl"

type launchd struct {
	dir string
	uid int
	run orchestrator.Runner
}

func (l *launchd) absolute(p string) bool {
	return path.IsAbs(p)
}

func (l *launchd) paths(id string) (label, path, domain, target string) {
	label = launchdLabel(id)
	domain = "gui/" + strconv.Itoa(l.uid)
	return label, filepath.Join(l.dir, label+".plist"), domain, domain + "/" + label
}

func (l *launchd) install(ctx context.Context, job Job) (State, error) {
	label, path, domain, target := l.paths(job.ID)
	data := renderPlist(label, job)
	_, matches, err := jobFileMatches(path, data)
	if err != nil {
		return State{}, err
	}
	st := State{Scheduler: "launchd", Paths: []string{path}}
	loaded := l.loaded(ctx, target)
	// launchd keeps the old definition of a loaded job until a bootout. The
	// new file goes in only after the bootout, so a file that matches means
	// that launchd runs it, and a failed bootout leaves a file that the next
	// install replaces.
	if loaded && !matches {
		if err := l.launchctl(ctx, "bootout", target); err != nil {
			log.Warnf("schedule: %v", err)
			st.Next = launchctl + " bootout " + target
			return st, nil
		}
		loaded = false
	}
	changed, err := writeJobFile(path, data)
	if err != nil {
		return State{}, err
	}
	st.Installed, st.Changed = true, changed
	if loaded {
		st.Enabled = true
		return st, nil
	}
	if err := l.launchctl(ctx, "bootstrap", domain, path); err != nil {
		log.Warnf("schedule: %v", err)
		st.Next = launchctl + " bootstrap " + domain + " " + shellQuote(path)
		return st, nil
	}
	st.Changed, st.Enabled = true, true
	return st, nil
}

func (l *launchd) check(ctx context.Context, job Job) (State, error) {
	label, path, _, target := l.paths(job.ID)
	found, matches, err := jobFileMatches(path, renderPlist(label, job))
	if err != nil {
		return State{}, err
	}
	st := State{Scheduler: "launchd", Installed: matches, Enabled: l.loaded(ctx, target)}
	if found {
		st.Paths = []string{path}
	}
	return st, nil
}

func (l *launchd) remove(ctx context.Context, id string) (State, error) {
	_, path, _, target := l.paths(id)
	st := State{Scheduler: "launchd"}
	if l.loaded(ctx, target) {
		if err := l.launchctl(ctx, "bootout", target); err != nil {
			log.Warnf("schedule: %v", err)
			st.Next = launchctl + " bootout " + target
		} else {
			st.Changed = true
		}
	}
	removed, err := removeJobFile(path)
	if err != nil {
		return st, err
	}
	if removed {
		st.Changed = true
		st.Paths = []string{path}
	}
	return st, nil
}

func (l *launchd) loaded(ctx context.Context, target string) bool {
	return l.launchctl(ctx, "print", target) == nil
}

// kickstart without -k leaves a run that is already going.
func (l *launchd) start(ctx context.Context, id string) (string, error) {
	_, _, _, target := l.paths(id)
	if err := l.launchctl(ctx, "kickstart", target); err != nil {
		log.Warnf("schedule: %v", err)
		return launchctl + " kickstart " + target, nil
	}
	return "", nil
}

func (l *launchd) launchctl(ctx context.Context, args ...string) error {
	_, err := l.run.Run(ctx, orchestrator.Command{Path: launchctl, Args: args})
	return err
}

// The job runs at 12:00 each day. launchd starts a run that the Mac missed
// while it slept when the Mac wakes.
func renderPlist(label string, job Job) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>`)
	b.WriteString(xmlText(label))
	b.WriteString("</string>\n\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, arg := range job.Command {
		b.WriteString("\t\t<string>" + xmlText(arg) + "</string>\n")
	}
	b.WriteString(`	</array>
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
`)
	return b.Bytes()
}

func xmlText(s string) string {
	return html.EscapeString(s)
}
