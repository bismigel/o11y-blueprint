package policy

import (
	"errors"
	"testing"
)

func TestPolicyModesAndEnvOverride(t *testing.T) {
	t.Setenv(EnvModeVar, "")

	strictPol, err := Resolve("", "", nil, 0, 0)
	if err != nil {
		t.Fatalf("resolve strict: %v", err)
	}
	if strictPol.Mode != ModeStrict || strictPol.LockedByEnv {
		t.Fatalf("expected unlocked strict mode, got %+v", strictPol)
	}
	if !errors.Is(strictPol.CheckDispatch(), ErrDisabledByPolicy) {
		t.Fatal("strict must block dispatch")
	}
	if !errors.Is(strictPol.CheckLiveVerify("https://example.com/healthz"), ErrDisabledByPolicy) {
		t.Fatal("strict must block live verify")
	}

	assistedPol, err := Resolve("assisted", "strict", []string{"shortlist.jiffley.com"}, 2, 60)
	if err != nil {
		t.Fatalf("resolve assisted: %v", err)
	}
	if err := assistedPol.CheckDispatch(); err != nil {
		t.Fatalf("assisted should allow single dispatch: %v", err)
	}
	if !errors.Is(assistedPol.CheckBatchDispatch(), ErrDisabledByPolicy) {
		t.Fatal("assisted must block batch dispatch")
	}
	if err := assistedPol.CheckLiveVerify("https://shortlist.jiffley.com/healthz"); err != nil {
		t.Fatalf("assisted should allow allowlisted target: %v", err)
	}
	if !errors.Is(assistedPol.CheckLiveVerify("https://evil.invalid/healthz"), ErrNotAllowlisted) {
		t.Fatal("assisted must block non-allowlisted target")
	}

	// Env var always overrides CLI and config.
	t.Setenv(EnvModeVar, "strict")
	locked, err := Resolve("yolo", "assisted", []string{"*"}, 4, 60)
	if err != nil {
		t.Fatalf("resolve locked: %v", err)
	}
	if locked.Mode != ModeStrict || !locked.LockedByEnv {
		t.Fatalf("O11Y_BLUEPRINT_MODE must override CLI/config, got %+v", locked)
	}
}
