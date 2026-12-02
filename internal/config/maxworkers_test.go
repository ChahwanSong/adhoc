package config

import (
	"strings"
	"testing"
)

// TestFlowMaxWorkers: [flow] max_workers sets the per-flow cap; max_par,
// its name before v0.10.4, still works (noted as deprecated, not a
// warning); with both, max_workers wins and a warning names the conflict.
func TestFlowMaxWorkers(t *testing.T) {
	c, err := Load(writeConfig(t, "[flow]\nmax_workers = 3\n"))
	if err != nil || c.Flow.MaxWorkers != 3 || len(c.Warnings) != 0 || len(c.Deprecated) != 0 {
		t.Errorf("max_workers = 3 -> %d, warnings %q, deprecated %q, %v", c.Flow.MaxWorkers, c.Warnings, c.Deprecated, err)
	}

	c, err = Load(writeConfig(t, "[flow]\nmax_par = 5\n"))
	if err != nil || c.Flow.MaxWorkers != 5 || len(c.Warnings) != 0 {
		t.Errorf("max_par = 5 -> %d, warnings %q, %v", c.Flow.MaxWorkers, c.Warnings, err)
	}
	if len(c.Deprecated) != 1 || !strings.Contains(c.Deprecated[0], "flow.max_par") || !strings.Contains(c.Deprecated[0], "max_workers") {
		t.Errorf("max_par alone: deprecated %q", c.Deprecated)
	}
	if c.Flow.MaxParOld != 0 {
		t.Errorf("MaxParOld left at %d", c.Flow.MaxParOld)
	}

	c, err = Load(writeConfig(t, "[flow]\nmax_par = 8\nmax_workers = 2\n"))
	if err != nil || c.Flow.MaxWorkers != 2 {
		t.Errorf("both -> %d, %v (want max_workers)", c.Flow.MaxWorkers, err)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "max_par = 8") || !strings.Contains(c.Warnings[0], "max_workers = 2") {
		t.Errorf("both: warnings %q", c.Warnings)
	}

	// Both set to the same value: no conflict, only the deprecated note.
	c, err = Load(writeConfig(t, "[flow]\nmax_par = 3\nmax_workers = 3\n"))
	if err != nil || c.Flow.MaxWorkers != 3 || len(c.Warnings) != 0 ||
		len(c.Deprecated) != 1 || !strings.Contains(c.Deprecated[0], "delete max_par") {
		t.Errorf("both same -> %d, warnings %q, deprecated %q, %v", c.Flow.MaxWorkers, c.Warnings, c.Deprecated, err)
	}

	// Nothing set: the default, no note.
	c, err = Load(writeConfig(t, "[flow]\nmodel = \"glm-5.3\"\n"))
	if err != nil || c.Flow.MaxWorkers != DefaultFlowMaxWorkers || len(c.Deprecated)+len(c.Warnings) != 0 || c.Flow.Model != "glm-5.3" {
		t.Errorf("unset -> %d, %q %q, model %q, %v", c.Flow.MaxWorkers, c.Warnings, c.Deprecated, c.Flow.Model, err)
	}
}
