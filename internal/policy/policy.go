package policy

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

type Mode string

const (
	ModeStrict   Mode = "strict"
	ModeAssisted Mode = "assisted"
	ModeYolo     Mode = "yolo"
)

const EnvModeVar = "O11Y_BLUEPRINT_MODE"

var (
	ErrDisabledByPolicy = errors.New("disabled by policy")
	ErrNotAllowlisted   = errors.New("target not in policy allowlist")
)

type Policy struct {
	Mode           Mode
	LockedByEnv    bool
	Allowlist      []string
	MaxConcurrency int
	WorkerTimeout  time.Duration
}

// Resolve computes the effective execution policy.
// O11Y_BLUEPRINT_MODE always overrides CLI and config values.
func Resolve(cliMode, cfgMode string, allowlist []string, maxConcurrency int, timeoutSeconds int) (*Policy, error) {
	raw := string(ModeStrict)
	locked := false

	if strings.TrimSpace(cfgMode) != "" {
		raw = strings.TrimSpace(cfgMode)
	}
	if strings.TrimSpace(cliMode) != "" {
		raw = strings.TrimSpace(cliMode)
	}
	if envVal := strings.TrimSpace(os.Getenv(EnvModeVar)); envVal != "" {
		raw = envVal
		locked = true
	}

	m := Mode(strings.ToLower(raw))
	switch m {
	case ModeStrict, ModeAssisted, ModeYolo:
	default:
		return nil, fmt.Errorf("invalid policy mode %q (expected strict, assisted, or yolo)", raw)
	}

	if maxConcurrency <= 0 {
		maxConcurrency = 4
	}
	if maxConcurrency > 8 {
		maxConcurrency = 8
	}
	timeout := time.Duration(timeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}

	cleanAllow := make([]string, 0, len(allowlist))
	for _, a := range allowlist {
		if s := strings.TrimSpace(strings.ToLower(a)); s != "" {
			cleanAllow = append(cleanAllow, s)
		}
	}

	return &Policy{
		Mode:           m,
		LockedByEnv:    locked,
		Allowlist:      cleanAllow,
		MaxConcurrency: maxConcurrency,
		WorkerTimeout:  timeout,
	}, nil
}

func (p *Policy) CheckDispatch() error {
	if p == nil || p.Mode == ModeStrict {
		return fmt.Errorf("%w: dispatch requires assisted or yolo mode", ErrDisabledByPolicy)
	}
	return nil
}

func (p *Policy) CheckBatchDispatch() error {
	if p == nil || p.Mode != ModeYolo {
		return fmt.Errorf("%w: batch phase dispatch requires yolo mode", ErrDisabledByPolicy)
	}
	return nil
}

func (p *Policy) CheckLiveVerify(target string) error {
	if p == nil || p.Mode == ModeStrict {
		return fmt.Errorf("%w: live verification requires assisted or yolo mode", ErrDisabledByPolicy)
	}
	if p.Mode == ModeYolo {
		return nil
	}
	// Assisted mode requires explicit allowlist match.
	if len(p.Allowlist) == 0 {
		return fmt.Errorf("%w: assisted mode requires allowlist entries in .o11y-blueprint.config.json", ErrNotAllowlisted)
	}
	host := extractHost(target)
	for _, allowed := range p.Allowlist {
		if allowed == "*" || allowed == strings.ToLower(target) || (host != "" && (allowed == host || strings.HasSuffix(host, "."+allowed))) {
			return nil
		}
	}
	return fmt.Errorf("%w: %q is not in allowlist", ErrNotAllowlisted, target)
}

func (p *Policy) AutoVerifyOnIngest() bool {
	return p != nil && p.Mode == ModeYolo
}

func extractHost(target string) string {
	t := strings.TrimSpace(target)
	if t == "" {
		return ""
	}
	if strings.Contains(t, "://") {
		if u, err := url.Parse(t); err == nil {
			return strings.ToLower(u.Hostname())
		}
	}
	if idx := strings.IndexByte(t, ':'); idx > 0 {
		t = t[:idx]
	}
	return strings.ToLower(t)
}
