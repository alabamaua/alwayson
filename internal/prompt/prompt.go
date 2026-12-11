// Package prompt loads system prompts kept in x-ray memory (Memory notes in
// --xray-memory-map with type=prompt, workspace=global and
// memory_key=prompt:<key>), with a short cache and a one-time seed.
package prompt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

// Reader is the read-only x-ray surface a Loader needs. *xray.Client
// implements it.
type Reader interface {
	SearchMemory(ctx context.Context, query, attr string, limit int) ([]xray.Note, error)
	GetMemoryNote(ctx context.Context, qn string) (*xray.Note, error)
}

// Writer saves a note through the lookup-before-save dedup (Seed only).
type Writer interface {
	Remember(ctx context.Context, text, title, typ, about, ttl string, extra map[string]string) error
}

// ErrMissing means the prompt is not in x-ray memory.
var ErrMissing = errors.New("system prompt not found in x-ray memory")

// Type is the memory note type of a system prompt.
const Type = "prompt"

// Workspace is the workspace attr of a shared (global) prompt note.
const Workspace = "global"

// MemoryKey is the memory_key attr for a prompt name.
func MemoryKey(key string) string { return "prompt:" + strings.TrimSpace(key) }

// Loader loads a system prompt from x-ray memory and caches it for TTL. With QN set it reads that note directly
// (get_graph_node); otherwise it searches the memory map for a note with
// type=prompt and memory_key=prompt:<Key>.
type Loader struct {
	Mem Reader
	Key string
	QN  string
	TTL time.Duration
	Now func() time.Time
	Log zerolog.Logger

	mu     sync.Mutex
	cached string
	at     time.Time
	qn     string
}

// Load returns the prompt text. A cached copy younger than TTL is reused.
// If x-ray fails and a cached copy exists, the stale copy is used with a
// warning. A missing prompt returns ErrMissing.
func (p *Loader) Load(ctx context.Context) (string, error) {
	if p == nil {
		return "", ErrMissing
	}
	now := p.now()
	p.mu.Lock()
	if p.cached != "" && p.TTL > 0 && now.Sub(p.at) < p.TTL {
		s := p.cached
		p.mu.Unlock()
		return s, nil
	}
	p.mu.Unlock()

	text, qn, err := p.fetch(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		if !errors.Is(err, ErrMissing) && p.cached != "" {
			p.Log.Warn().Err(err).Str("component", "prompt").Str("prompt_key", p.Key).Msg("system prompt reload failed; using cached copy")
			return p.cached, nil
		}
		return "", err
	}
	p.cached, p.at, p.qn = text, now, qn
	return text, nil
}

// Source describes where the prompt was loaded from (for logs).
func (p *Loader) Source() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.qn != "" {
		return p.qn
	}
	if p.QN != "" {
		return p.QN
	}
	return MemoryKey(p.Key)
}

func (p *Loader) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Loader) fetch(ctx context.Context) (string, string, error) {
	if p.Mem == nil {
		return "", "", fmt.Errorf("%w: x-ray memory is not configured", ErrMissing)
	}
	if qn := strings.TrimSpace(p.QN); qn != "" {
		n, err := p.Mem.GetMemoryNote(ctx, qn)
		if err != nil {
			return "", "", fmt.Errorf("load system prompt %s: %w", qn, err)
		}
		if n == nil || strings.TrimSpace(n.Text) == "" {
			return "", "", fmt.Errorf("%w (qn %s)", ErrMissing, qn)
		}
		return strings.TrimSpace(n.Text), qn, nil
	}
	key := MemoryKey(p.Key)
	notes, err := p.Mem.SearchMemory(ctx, key, "memory_key="+key, 20)
	if err != nil {
		return "", "", fmt.Errorf("load system prompt %s: %w", key, err)
	}
	for _, n := range notes {
		if n.Attrs["memory_key"] != key || !strings.EqualFold(n.Attrs["type"], Type) {
			continue
		}
		text := strings.TrimSpace(n.Text)
		// Search previews are short; read the full note when we have its qn.
		if n.QN != "" {
			if full, err := p.Mem.GetMemoryNote(ctx, n.QN); err == nil && full != nil && strings.TrimSpace(full.Text) != "" {
				text = strings.TrimSpace(full.Text)
			}
		}
		if text != "" {
			return text, n.QN, nil
		}
	}
	return "", "", fmt.Errorf("%w (memory_key %s in the memory map)", ErrMissing, key)
}

// Seed saves text as a system prompt (type=prompt, workspace=global,
// memory_key=prompt:<key>, ttl never). It goes through the lookup-before-save
// path: a stored note with the same key is replaced when the text changed
// and left alone when it did not. Callers that must never overwrite an
// existing prompt call it only when Load returned ErrMissing.
func Seed(ctx context.Context, mem Writer, key, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("seed prompt is empty")
	}
	if mem == nil {
		return fmt.Errorf("x-ray memory is not configured")
	}
	extra := map[string]string{
		"workspace":   Workspace,
		"memory_key":  MemoryKey(key),
		"prompt_hash": hash16(text),
		"source":      "seed",
	}
	return mem.Remember(ctx, text, "system prompt "+key, Type, key, "never", extra)
}

func hash16(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
