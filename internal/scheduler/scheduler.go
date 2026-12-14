// Package scheduler runs deferred and repeating agent jobs, such as "cluster
// report in 5 min". A job is a prompt run later by a headless chat engine;
// its result is logged, saved in x-ray memory (type=report) and kept for the
// UI. Pending jobs are saved in x-ray (type=scheduled_task,
// memory_key=scheduled_task:<id>) and reloaded on start.
package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

// Kinds of job.
const (
	KindClusterReport = "cluster_report"
	KindPrompt        = "prompt"
)

// Statuses of a job.
const (
	StatusPending   = "pending"
	StatusRunning   = "running"
	StatusDone      = "done"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
	StatusMissed    = "missed"
)

// Memory note types.
const (
	NoteTypeJob    = "scheduled_task"
	NoteTypeReport = "report"
)

// ClusterReportPrompt is the built-in prompt of a cluster_report job.
const ClusterReportPrompt = `Write a short cluster report for the on-call engineer. Use the tools: get_health for overall health, get_issues for open issues (status open), get_events for recent Warning events, and list_actors for AX tasks (agent actors) if it is offered. Structure: 1) overall status in one line, 2) open issues by severity with ids and services, 3) notable recent Warning events, 4) actors that are not Running, 5) what to look at first. Be concrete and brief; say when data is missing.`

// Executor runs one prompt to a final text answer.
type Executor interface {
	Execute(ctx context.Context, prompt string) (string, error)
}

// Memory is the x-ray surface used for persistence (*xray.Client).
type Memory interface {
	Remember(ctx context.Context, text, title, typ, about, ttl string, extra map[string]string) error
	SearchMemory(ctx context.Context, query, attr string, limit int) ([]xray.Note, error)
}

// Job is one scheduled task.
type Job struct {
	ID         string    `json:"id"`
	Title      string    `json:"title,omitempty"`
	Kind       string    `json:"kind"`
	Prompt     string    `json:"prompt,omitempty"`
	DueAt      time.Time `json:"due_at"`
	Every      string    `json:"every,omitempty"` // Go duration; empty = once
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	LastRunAt  time.Time `json:"last_run_at,omitzero"`
	LastResult string    `json:"last_result,omitempty"`
	LastError  string    `json:"last_error,omitempty"`
	Runs       int       `json:"runs"`
}

// Run is one finished execution, kept for the UI.
type Run struct {
	JobID  string    `json:"job_id"`
	Title  string    `json:"title,omitempty"`
	At     time.Time `json:"at"`
	Status string    `json:"status"`
	Text   string    `json:"text,omitempty"`
	Error  string    `json:"error,omitempty"`
}

// Options configure a Scheduler.
type Options struct {
	Workspace  string
	MaxJobs    int           // pending jobs, default 20
	MinDelay   time.Duration // default 1m
	MaxDelay   time.Duration // default 7d
	MinEvery   time.Duration // default 15m
	RunTimeout time.Duration // default 3m
	Grace      time.Duration // overdue jobs within this run on start, default 1h
	KeepRuns   int           // default 50
	Log        zerolog.Logger
	Now        func() time.Time
}

// Scheduler holds jobs and runs them when due.
type Scheduler struct {
	exec Executor
	mem  Memory // may be nil: no persistence
	opts Options

	mu   sync.Mutex
	jobs map[string]*Job
	runs []Run
	wake chan struct{}
}

// New returns a Scheduler. mem may be nil.
func New(exec Executor, mem Memory, opts Options) *Scheduler {
	if opts.MaxJobs <= 0 {
		opts.MaxJobs = 20
	}
	if opts.MinDelay <= 0 {
		opts.MinDelay = time.Minute
	}
	if opts.MaxDelay <= 0 {
		opts.MaxDelay = 7 * 24 * time.Hour
	}
	if opts.MinEvery <= 0 {
		opts.MinEvery = 15 * time.Minute
	}
	if opts.RunTimeout <= 0 {
		opts.RunTimeout = 3 * time.Minute
	}
	if opts.Grace <= 0 {
		opts.Grace = time.Hour
	}
	if opts.KeepRuns <= 0 {
		opts.KeepRuns = 50
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	opts.Log = opts.Log.With().Str("component", "scheduler").Logger()
	return &Scheduler{exec: exec, mem: mem, opts: opts, jobs: map[string]*Job{}, wake: make(chan struct{}, 1)}
}

// Request is a new job as given by the schedule_task tool.
type Request struct {
	In     string // delay, e.g. 5m or "5 min"
	At     string // RFC3339 time; In or At
	Kind   string
	Prompt string
	Every  string
	Title  string
}

// Schedule validates and adds a job.
func (s *Scheduler) Schedule(ctx context.Context, r Request) (Job, error) {
	now := s.opts.Now()
	kind := strings.TrimSpace(r.Kind)
	if kind == "" {
		kind = KindClusterReport
		if strings.TrimSpace(r.Prompt) != "" {
			kind = KindPrompt
		}
	}
	if kind != KindClusterReport && kind != KindPrompt {
		return Job{}, fmt.Errorf("kind must be %s or %s", KindClusterReport, KindPrompt)
	}
	prompt := strings.TrimSpace(r.Prompt)
	if kind == KindPrompt && prompt == "" {
		return Job{}, fmt.Errorf("kind=prompt needs a prompt")
	}
	if len(prompt) > 4000 {
		return Job{}, fmt.Errorf("prompt is too long (max 4000 characters)")
	}
	var due time.Time
	switch {
	case strings.TrimSpace(r.In) != "" && strings.TrimSpace(r.At) != "":
		return Job{}, fmt.Errorf("give in or at, not both")
	case strings.TrimSpace(r.In) != "":
		d, err := ParseDelay(r.In)
		if err != nil {
			return Job{}, err
		}
		due = now.Add(d)
	case strings.TrimSpace(r.At) != "":
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(r.At))
		if err != nil {
			return Job{}, fmt.Errorf("at must be RFC3339, e.g. 2026-12-15T14:00:00Z: %w", err)
		}
		due = t
	default:
		return Job{}, fmt.Errorf("give in (e.g. 5m) or at (RFC3339)")
	}
	if d := due.Sub(now); d < s.opts.MinDelay-time.Second || d > s.opts.MaxDelay {
		return Job{}, fmt.Errorf("the job must start between %s and %s from now", s.opts.MinDelay, s.opts.MaxDelay)
	}
	every := ""
	if strings.TrimSpace(r.Every) != "" {
		d, err := ParseDelay(r.Every)
		if err != nil {
			return Job{}, fmt.Errorf("every: %w", err)
		}
		if d < s.opts.MinEvery {
			return Job{}, fmt.Errorf("every must be at least %s", s.opts.MinEvery)
		}
		every = d.String()
	}
	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = "Cluster report"
		if kind == KindPrompt {
			title = truncate(prompt, 60)
		}
	}
	job := Job{ID: newID(), Title: truncate(title, 120), Kind: kind, Prompt: prompt, DueAt: due.UTC(), Every: every, Status: StatusPending, CreatedAt: now.UTC()}

	s.mu.Lock()
	if s.pendingLocked() >= s.opts.MaxJobs {
		s.mu.Unlock()
		return Job{}, fmt.Errorf("too many pending jobs (max %d); cancel one first", s.opts.MaxJobs)
	}
	stored := job // the loop changes the stored copy; job stays ours
	s.jobs[job.ID] = &stored
	s.mu.Unlock()

	s.persist(ctx, job)
	s.opts.Log.Info().Str("task_id", job.ID).Str("kind", kind).Time("due_at", job.DueAt).Str("every", every).Msg("job scheduled")
	s.poke()
	return job, nil
}

// Cancel cancels a pending job.
func (s *Scheduler) Cancel(ctx context.Context, id string) (Job, error) {
	s.mu.Lock()
	j, ok := s.jobs[id]
	if !ok {
		s.mu.Unlock()
		return Job{}, fmt.Errorf("no job %q", id)
	}
	if j.Status != StatusPending {
		st := j.Status
		s.mu.Unlock()
		return Job{}, fmt.Errorf("job %q is %s, not pending", id, st)
	}
	j.Status = StatusCancelled
	out := *j
	s.mu.Unlock()
	s.persist(ctx, out)
	s.poke()
	return out, nil
}

// Jobs returns all jobs, pending first by due time, then the rest newest first.
func (s *Scheduler) Jobs() []Job {
	s.mu.Lock()
	out := make([]Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		out = append(out, *j)
	}
	s.mu.Unlock()
	sort.Slice(out, func(a, b int) bool {
		pa, pb := out[a].Status == StatusPending, out[b].Status == StatusPending
		if pa != pb {
			return pa
		}
		if pa {
			return out[a].DueAt.Before(out[b].DueAt)
		}
		return out[a].CreatedAt.After(out[b].CreatedAt)
	})
	return out
}

// Runs returns finished runs, newest first.
func (s *Scheduler) Runs() []Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Run, len(s.runs))
	for i, r := range s.runs {
		out[len(s.runs)-1-i] = r
	}
	return out
}

// Load reloads jobs saved in x-ray. Overdue jobs within Grace stay pending
// (they run at once); older one-shot jobs become missed and repeating ones
// move to their next slot.
func (s *Scheduler) Load(ctx context.Context) error {
	if s.mem == nil {
		return nil
	}
	notes, err := s.mem.SearchMemory(ctx, NoteTypeJob, "type="+NoteTypeJob, 50)
	if err != nil {
		return err
	}
	now := s.opts.Now()
	loaded := 0
	for _, n := range notes {
		if s.opts.Workspace != "" && n.Attrs["workspace"] != "" && n.Attrs["workspace"] != s.opts.Workspace {
			continue
		}
		var j Job
		if err := json.Unmarshal([]byte(n.Text), &j); err != nil || j.ID == "" {
			continue
		}
		if j.Status == StatusRunning {
			j.Status = StatusPending // interrupted by a restart
		}
		if j.Status != StatusPending {
			continue
		}
		s.mu.Lock()
		if _, dup := s.jobs[j.ID]; dup {
			s.mu.Unlock()
			continue
		}
		s.mu.Unlock()
		if now.Sub(j.DueAt) > s.opts.Grace {
			if every, _ := time.ParseDuration(j.Every); every > 0 {
				for !j.DueAt.After(now) {
					j.DueAt = j.DueAt.Add(every)
				}
			} else {
				j.Status = StatusMissed
				s.persist(ctx, j)
			}
		}
		jj := j
		s.mu.Lock()
		s.jobs[j.ID] = &jj
		s.mu.Unlock()
		if j.Status == StatusPending {
			loaded++
		}
	}
	s.opts.Log.Info().Int("pending", loaded).Msg("scheduled jobs loaded from x-ray")
	s.poke()
	return nil
}

// Start runs the loop until ctx ends.
func (s *Scheduler) Start(ctx context.Context) {
	go s.loop(ctx)
}

func (s *Scheduler) loop(ctx context.Context) {
	t := time.NewTimer(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wake:
		}
		s.RunDue(ctx)
		wait := time.Minute
		if next, ok := s.nextDue(); ok {
			if d := next.Sub(s.opts.Now()); d < wait {
				wait = max(d, 100*time.Millisecond)
			}
		}
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		t.Reset(wait)
	}
}

// RunDue runs every job that is due now, one at a time.
func (s *Scheduler) RunDue(ctx context.Context) {
	for {
		j, ok := s.takeDue()
		if !ok || ctx.Err() != nil {
			return
		}
		s.run(ctx, j)
	}
}

func (s *Scheduler) takeDue() (Job, bool) {
	now := s.opts.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var due *Job
	for _, j := range s.jobs {
		if j.Status == StatusPending && !j.DueAt.After(now) && (due == nil || j.DueAt.Before(due.DueAt)) {
			due = j
		}
	}
	if due == nil {
		return Job{}, false
	}
	due.Status = StatusRunning
	return *due, true
}

func (s *Scheduler) run(ctx context.Context, j Job) {
	prompt := j.Prompt
	if j.Kind == KindClusterReport {
		prompt = ClusterReportPrompt
		if j.Prompt != "" {
			prompt += "\n\nAlso: " + j.Prompt
		}
	}
	start := s.opts.Now()
	s.opts.Log.Info().Str("task_id", j.ID).Str("kind", j.Kind).Msg("job started")
	rctx, cancel := context.WithTimeout(ctx, s.opts.RunTimeout)
	text, err := s.exec.Execute(rctx, prompt)
	cancel()

	run := Run{JobID: j.ID, Title: j.Title, At: start.UTC(), Status: StatusDone, Text: text}
	if err != nil {
		run.Status, run.Error = StatusFailed, err.Error()
		s.opts.Log.Warn().Err(err).Str("task_id", j.ID).Msg("job failed")
	} else {
		s.opts.Log.Info().Bool("report", true).Str("task_id", j.ID).Str("title", j.Title).Str("text", text).Msg("job report")
		s.saveReport(ctx, j, start, text)
	}

	s.mu.Lock()
	cur, ok := s.jobs[j.ID]
	if !ok {
		s.mu.Unlock()
		return
	}
	cur.Runs++
	cur.LastRunAt = start.UTC()
	cur.LastResult = truncate(text, 4000)
	cur.LastError = run.Error
	every, _ := time.ParseDuration(cur.Every)
	switch {
	case cur.Status == StatusCancelled:
	case every > 0:
		cur.Status = StatusPending
		now := s.opts.Now()
		for !cur.DueAt.After(now) {
			cur.DueAt = cur.DueAt.Add(every)
		}
	default:
		cur.Status = run.Status
	}
	out := *cur
	s.runs = append(s.runs, run)
	if len(s.runs) > s.opts.KeepRuns {
		s.runs = s.runs[len(s.runs)-s.opts.KeepRuns:]
	}
	s.mu.Unlock()
	s.persist(ctx, out)
}

func (s *Scheduler) nextDue() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var next time.Time
	for _, j := range s.jobs {
		if j.Status == StatusPending && (next.IsZero() || j.DueAt.Before(next)) {
			next = j.DueAt
		}
	}
	return next, !next.IsZero()
}

func (s *Scheduler) pendingLocked() int {
	n := 0
	for _, j := range s.jobs {
		if j.Status == StatusPending || j.Status == StatusRunning {
			n++
		}
	}
	return n
}

func (s *Scheduler) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) persist(ctx context.Context, j Job) {
	if s.mem == nil {
		return
	}
	b, err := json.Marshal(j)
	if err != nil {
		return
	}
	extra := map[string]string{
		"memory_key": NoteTypeJob + ":" + j.ID,
		"workspace":  s.opts.Workspace,
		"task_id":    j.ID,
		"status":     j.Status,
		"kind":       j.Kind,
		"due_at":     j.DueAt.Format(time.RFC3339),
		"every":      j.Every,
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := s.mem.Remember(pctx, string(b), "Scheduled task "+j.ID+": "+j.Title, NoteTypeJob, "", "8d", extra); err != nil {
		s.opts.Log.Warn().Err(err).Str("task_id", j.ID).Msg("saving job in x-ray failed")
	}
}

func (s *Scheduler) saveReport(ctx context.Context, j Job, at time.Time, text string) {
	if s.mem == nil || strings.TrimSpace(text) == "" {
		return
	}
	extra := map[string]string{
		"memory_key": NoteTypeReport + ":" + j.ID + ":" + at.UTC().Format("20060102T150405Z"),
		"workspace":  s.opts.Workspace,
		"task_id":    j.ID,
		"kind":       j.Kind,
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	title := fmt.Sprintf("%s (%s)", j.Title, at.UTC().Format("2006-01-02 15:04 UTC"))
	if err := s.mem.Remember(pctx, text, title, NoteTypeReport, "", "30d", extra); err != nil {
		s.opts.Log.Warn().Err(err).Str("task_id", j.ID).Msg("saving report in x-ray failed")
	}
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "t-" + hex.EncodeToString(b)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
