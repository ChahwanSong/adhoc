package doctor

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestSecretValuesShowModelIDs: Claude Code's model settings hold model
// ids and labels (glm-5.3, "Corp GLM"), not credentials, so doctor shows
// them; every other ANTHROPIC_* value, and a model-ish name that also says
// key or token, stays masked.
func TestSecretValuesShowModelIDs(t *testing.T) {
	environ := []string{
		"ANTHROPIC_MODEL=glm-5.3", "ANTHROPIC_DEFAULT_MODEL=glm-5.3-air", "ANTHROPIC_SMALL_FAST_MODEL=glm-fast",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=corp-haiku", "ANTHROPIC_DEFAULT_SONNET_MODEL_NAME=Corp GLM",
		"ANTHROPIC_DEFAULT_OPUS_MODEL_DESCRIPTION=big one", "ANTHROPIC_CUSTOM_MODEL_OPTION=qwen-max",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_NAME=Qwen",
		"ANTHROPIC_BASE_URL=https://gw.example", "ANTHROPIC_AUTH_TOKEN=tok-123456",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_API_KEY=key-998877", "ANTHROPIC_CUSTOM_HEADERS=X-Team: storage",
	}
	secrets := SecretValues(environ, map[string]string{"ANTHROPIC_DEFAULT_FABLE_MODEL": "corp-fable"})
	for _, shown := range []string{"glm-5.3", "glm-5.3-air", "glm-fast", "corp-haiku", "Corp GLM", "big one", "qwen-max", "Qwen", "corp-fable"} {
		if slices.Contains(secrets, shown) {
			t.Errorf("model setting %q is masked", shown)
		}
	}
	for _, masked := range []string{"https://gw.example", "tok-123456", "key-998877", "X-Team: storage"} {
		if !slices.Contains(secrets, masked) {
			t.Errorf("%q is not masked (secrets %q)", masked, secrets)
		}
	}
	if got := Redact("requested glm-5.3 via https://gw.example", secrets); got != "requested glm-5.3 via ***" {
		t.Errorf("Redact = %q", got)
	}
}

// TestModelVars: the model id variables (labels left out) map their values
// to their names, the most specific first; the settings env block wins
// over the environment.
func TestModelVars(t *testing.T) {
	got := modelVars([]string{"ANTHROPIC_MODEL=glm-5.3", "ANTHROPIC_DEFAULT_HAIKU_MODEL=glm-air", "ANTHROPIC_DEFAULT_SONNET_MODEL_NAME=GLM",
		"ANTHROPIC_SMALL_FAST_MODEL=glm-air", "ANTHROPIC_BASE_URL=https://gw"},
		map[string]string{"ANTHROPIC_DEFAULT_SONNET_MODEL": "glm-5.3", "ANTHROPIC_MODEL": "glm-5.3"})
	want := map[string][]string{
		"glm-5.3": {"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_MODEL"},
		"glm-air": {"ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_SMALL_FAST_MODEL"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("modelVars = %v, want %v", got, want)
	}
	if s := shownModels([]string{"glm-5.3", "other"}, got); s != "glm-5.3 ($ANTHROPIC_DEFAULT_SONNET_MODEL), other" {
		t.Errorf("shownModels = %q", s)
	}
	if remapped("sonnet", []string{"glm-5.3"}, got) || !remapped("opus", []string{"glm-5.3"}, got) || remapped("", []string{"x"}, got) {
		t.Error("remapped: a configured alias mapping or no --model counted as a surprise, or an unmapped alias did not")
	}
}

// TestModelHints: the hints for a rejected model suggest a model id the
// gateway serves (not only Anthropic aliases) and, behind a gateway,
// ANTHROPIC_MODEL in the settings env block plus the haiku mapping.
func TestModelHints(t *testing.T) {
	h := modelHint("default", "", true)
	for _, want := range []string{"[profiles.default] model", "glm-5.3", "ANTHROPIC_MODEL", "~/.claude/settings.json", "ANTHROPIC_DEFAULT_HAIKU_MODEL"} {
		if !strings.Contains(h, want) {
			t.Errorf("modelHint(default model, gateway) lacks %q: %s", want, h)
		}
	}
	if h := modelHint("default", "", false); strings.Contains(h, "ANTHROPIC_") {
		t.Errorf("modelHint without a gateway names variables: %s", h)
	}
	// A configured alias can be mapped; a full id has nothing to map.
	if h := modelHint("default", "sonnet", true); !strings.Contains(h, "ANTHROPIC_DEFAULT_SONNET_MODEL") || strings.Contains(h, "HAIKU") {
		t.Errorf("modelHint(alias, gateway): %s", h)
	}
	if h := modelHint("default", "glm-5.3", true); strings.Contains(h, "ANTHROPIC_DEFAULT_") || !strings.Contains(h, "gateway's model list") {
		t.Errorf("modelHint(id, gateway): %s", h)
	}
	if h := schemaModelHint("glm-5.3", true, true); strings.Contains(h, "ANTHROPIC_DEFAULT_") || !strings.Contains(h, "gateway's model list") {
		t.Errorf("schemaModelHint(id, gateway): %s", h)
	}
	h = schemaModelHint("", false, true)
	for _, want := range []string{"no --model", "[flow] model", "glm-5.3", "ANTHROPIC_MODEL"} {
		if !strings.Contains(h, want) {
			t.Errorf("schemaModelHint(default, gateway) lacks %q: %s", want, h)
		}
	}
}
