// Package actors manages AX Tasks (Agent Substrate actors) through the ax
// CLI, which talks to ax-server ($AX_SERVER). Listing and describing are
// read-only; suspend and resume need Options.Actions, and the agent's own
// task (Options.Self) is never suspended.
package actors

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Runner runs the ax CLI and returns its stdout. Tests use a fake.
type Runner interface {
	Run(ctx context.Context, args ...string) (string, error)
}

// ExecRunner runs a real binary with AX_SERVER set.
type ExecRunner struct {
	Bin    string // default "ax"
	Server string // AX_SERVER; empty keeps the environment's value
}

// Run implements Runner.
func (r ExecRunner) Run(ctx context.Context, args ...string) (string, error) {
	bin := r.Bin
	if bin == "" {
		bin = "ax"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = os.Environ()
	if r.Server != "" {
		cmd.Env = append(cmd.Env, "AX_SERVER="+r.Server)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return "", fmt.Errorf("ax %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return out.String(), nil
}

// Actor is one AX Task.
type Actor struct {
	Name     string `json:"name"`
	Atespace string `json:"atespace,omitempty"`
	State    string `json:"state"`
	Actor    string `json:"actor,omitempty"`
	Age      string `json:"age,omitempty"`
}

// Detail is the safe subset of `ax describe task`.
type Detail struct {
	Actor
	Image      string      `json:"image,omitempty"`
	Gateway    string      `json:"gateway,omitempty"`
	Resources  string      `json:"resources,omitempty"`
	Attempt    string      `json:"attempt,omitempty"`
	Conditions []Condition `json:"conditions,omitempty"`
}

// Condition is one task condition.
type Condition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// Options configure a Manager.
type Options struct {
	Actions bool          // allow suspend/resume
	Self    string        // own task name, never suspended
	Timeout time.Duration // per ax call, default 15s
}

// Manager lists and controls AX Tasks.
type Manager struct {
	run  Runner
	opts Options
}

// New returns a Manager.
func New(r Runner, opts Options) *Manager {
	if opts.Timeout <= 0 {
		opts.Timeout = 15 * time.Second
	}
	return &Manager{run: r, opts: opts}
}

// ActionsAllowed reports whether suspend/resume are enabled.
func (m *Manager) ActionsAllowed() bool { return m != nil && m.opts.Actions }

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

func checkName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid actor name %q", name)
	}
	return nil
}

func (m *Manager) ax(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, m.opts.Timeout)
	defer cancel()
	return m.run.Run(ctx, args...)
}

// List returns all tasks.
func (m *Manager) List(ctx context.Context) ([]Actor, error) {
	out, err := m.ax(ctx, "get", "tasks")
	if err != nil {
		return nil, err
	}
	return parseList(out), nil
}

// Describe returns one task.
func (m *Manager) Describe(ctx context.Context, name string) (*Detail, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	out, err := m.ax(ctx, "describe", "task", name)
	if err != nil {
		return nil, err
	}
	return parseDescribe(out), nil
}

// Suspend checkpoints and suspends a task.
func (m *Manager) Suspend(ctx context.Context, name string) error {
	if err := m.checkAction(name); err != nil {
		return err
	}
	if m.opts.Self != "" && name == m.opts.Self {
		return fmt.Errorf("refusing to suspend %q: it is this agent's own task", name)
	}
	_, err := m.ax(ctx, "suspend", "task", name)
	return err
}

// Resume resumes a suspended task.
func (m *Manager) Resume(ctx context.Context, name string) error {
	if err := m.checkAction(name); err != nil {
		return err
	}
	_, err := m.ax(ctx, "resume", "task", name)
	return err
}

func (m *Manager) checkAction(name string) error {
	if !m.opts.Actions {
		return fmt.Errorf("actor actions are disabled (start with --actor-actions)")
	}
	return checkName(name)
}

// parseList reads the `ax get tasks` table: NAME ATESPACE STATE ACTOR AGE.
func parseList(out string) []Actor {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	res := []Actor{}
	if len(lines) == 0 {
		return res
	}
	head := strings.Fields(lines[0])
	idx := map[string]int{}
	for i, h := range head {
		idx[strings.ToUpper(h)] = i
	}
	if _, ok := idx["NAME"]; !ok {
		return res
	}
	get := func(f []string, k string) string {
		if i, ok := idx[k]; ok && i < len(f) {
			return f[i]
		}
		return ""
	}
	for _, l := range lines[1:] {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		res = append(res, Actor{Name: get(f, "NAME"), Atespace: get(f, "ATESPACE"), State: get(f, "STATE"), Actor: get(f, "ACTOR"), Age: get(f, "AGE")})
	}
	return res
}

// parseDescribe keeps only known keys (no commands or env).
func parseDescribe(out string) *Detail {
	d := &Detail{}
	inCond := false
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "Conditions:") {
			inCond = true
			continue
		}
		if inCond {
			f := strings.Fields(t)
			if len(f) < 2 || f[0] == "TYPE" {
				continue
			}
			c := Condition{Type: f[0], Status: f[1]}
			if len(f) > 2 {
				c.Reason = f[2]
			}
			if len(f) > 3 {
				c.Message = strings.Join(f[3:], " ")
			}
			d.Conditions = append(d.Conditions, c)
			continue
		}
		k, v, ok := strings.Cut(t, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "Name":
			d.Name = v
		case "Atespace":
			d.Atespace = v
		case "State":
			d.State = v
		case "Actor":
			d.Actor.Actor = v
		case "Image":
			d.Image = v
		case "Gateway":
			d.Gateway = v
		case "Resources":
			d.Resources = v
		case "Attempt":
			d.Attempt = v
		}
	}
	return d
}
