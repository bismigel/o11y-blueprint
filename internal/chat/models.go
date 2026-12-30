package chat

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type PiModel struct {
	ID       string `json:"id"` // provider/model
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Context  string `json:"context,omitempty"`
	Thinking bool   `json:"thinking,omitempty"`
}

// ParseModelSpec splits "provider/model" into provider and model.
// If no "/" is present, provider is empty and model is the raw string.
func ParseModelSpec(spec string) (provider, model string) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", ""
	}
	if i := strings.IndexByte(spec, '/'); i > 0 {
		return spec[:i], spec[i+1:]
	}
	return "", spec
}

// ModelArgs returns CLI flags for `pi` when a model spec is provided.
func ModelArgs(spec string) []string {
	prov, mod := ParseModelSpec(spec)
	if mod == "" {
		return nil
	}
	if prov != "" {
		return []string{"--provider", prov, "--model", mod}
	}
	return []string{"--model", mod}
}

// ListPiModels queries `pi --list-models` and reads the default model from ~/.pi/agent/settings.json.
func ListPiModels(ctx context.Context, piBinary string) ([]PiModel, string, error) {
	if piBinary == "" {
		piBinary = "pi"
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(tctx, piBinary, "--list-models")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, DefaultPiModel(), err
	}
	return ParseListModelsOutput(string(out)), DefaultPiModel(), nil
}

// ParseListModelsOutput parses the tabular output of `pi --list-models`.
func ParseListModelsOutput(raw string) []PiModel {
	var models []PiModel
	for _, ln := range strings.Split(raw, "\n") {
		fields := strings.Fields(ln)
		if len(fields) < 2 {
			continue
		}
		if strings.EqualFold(fields[0], "provider") && strings.EqualFold(fields[1], "model") {
			continue
		}
		m := PiModel{
			ID:       fields[0] + "/" + fields[1],
			Provider: fields[0],
			Model:    fields[1],
		}
		if len(fields) >= 3 {
			m.Context = fields[2]
		}
		if len(fields) >= 5 {
			m.Thinking = strings.EqualFold(fields[4], "yes")
		}
		models = append(models, m)
	}
	return models
}

// DefaultPiModel reads defaultProvider/defaultModel from ~/.pi/agent/settings.json if present.
func DefaultPiModel() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(home, ".pi", "agent", "settings.json"))
	if err != nil {
		return ""
	}
	var s struct {
		DefaultProvider string `json:"defaultProvider"`
		DefaultModel    string `json:"defaultModel"`
	}
	if json.Unmarshal(b, &s) != nil || s.DefaultModel == "" {
		return ""
	}
	if s.DefaultProvider != "" {
		return s.DefaultProvider + "/" + s.DefaultModel
	}
	return s.DefaultModel
}
