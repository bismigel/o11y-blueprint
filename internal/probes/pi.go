package probes

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

// runDeepPiAppProbe invokes local `pi` in strictly read-only mode
// (`--tools read,grep,find,ls --mode json --no-session`) using the o11y-probe-app skill.
func runDeepPiAppProbe(
	ctx context.Context,
	repoDir string,
	piBinary string,
	runner func(ctx context.Context, dir string, args []string) (string, error),
) ([]model.Journey, error) {
	if piBinary == "" {
		piBinary = "pi"
	}
	args := []string{
		"--tools", "read,grep,find,ls",
		"--mode", "json",
		"--no-session",
		"-p", "/skill:o11y-probe-app Inspect this repository and return the JSON journeys object.",
	}
	var out string
	var err error
	if runner != nil {
		out, err = runner(ctx, repoDir, args)
	} else {
		cmd := exec.CommandContext(ctx, piBinary, args...)
		cmd.Dir = repoDir
		b, runErr := cmd.CombinedOutput()
		out, err = string(b), runErr
	}
	if err != nil {
		return nil, err
	}
	return parsePiJourneys(out), nil
}

func parsePiJourneys(output string) []model.Journey {
	start := strings.Index(output, "{")
	end := strings.LastIndex(output, "}")
	if start < 0 || end <= start {
		return nil
	}
	var parsed struct {
		Journeys []model.Journey `json:"journeys"`
	}
	if err := json.Unmarshal([]byte(output[start:end+1]), &parsed); err != nil {
		return nil
	}
	return parsed.Journeys
}
